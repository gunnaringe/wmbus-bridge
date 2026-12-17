// Command wmbus-relay runs on a small machine next to the meter (a Pi Zero
// W is enough): it reads the dongle with rtl_sdr, keeps only the bursts of
// signal, and serves them to decoders (wmbus-bridge -source
// relay://HOST:PORT). It needs no key and no MQTT, and never decodes
// anything. Instead of 26 Mbit/s of raw I/Q, a few KB per telegram cross the
// network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gunnaringe/wmbus-bridge/internal/burst"
	"github.com/gunnaringe/wmbus-bridge/internal/relay"
	"github.com/gunnaringe/wmbus-bridge/internal/source"
)

var version = "dev"

type options struct {
	source, device, rtlSDR string
	gain, minLevel         float64
	ppm                    int
	flatRestart            time.Duration
}

// Radio parameters the decoder expects (see internal/demod).
const (
	frequencyHz = 868_950_000
	sampleRate  = 1_600_000
)

func main() {
	os.Exit(relayMain(os.Args[1:]))
}

func relayMain(args []string) int {
	fs := flag.NewFlagSet("wmbus-relay", flag.ExitOnError)
	var o options
	fs.StringVar(&o.source, "source", "rtl_sdr", `I/Q source: "rtl_sdr", "rtl_tcp://HOST:PORT" or "file:PATH"`)
	fs.StringVar(&o.device, "device", "0", "dongle for rtl_sdr: index or serial number")
	fs.StringVar(&o.rtlSDR, "rtl-sdr", "rtl_sdr", "path to the rtl_sdr command")
	fs.Float64Var(&o.gain, "gain", 0, "tuner gain in dB, 0 for automatic")
	fs.IntVar(&o.ppm, "ppm", 0, "frequency correction in ppm")
	fs.Float64Var(&o.minLevel, "min-level", 1.0, "noise level below which the radio counts as dead (logged and sent to the decoder)")
	fs.DurationVar(&o.flatRestart, "flat-restart", 5*time.Minute, "restart rtl_sdr after this long with a dead (flat) signal or no samples; 0 disables")
	listen := fs.String("listen", ":1235", "address decoders connect to")
	ratio := fs.Float64("ratio", 1.5, "a burst starts when block power exceeds the noise floor by this factor")
	showVersion := fs.Bool("version", false, "print version and exit")
	fs.Parse(args)
	if *showVersion {
		fmt.Println(version)
		return 0
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := runRelay(o, *listen, *ratio, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("exiting", "err", err)
		return 1
	}
	return 0
}

func runRelay(o options, listen string, ratio float64, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	srv := &relay.Server{Log: log}
	go func() {
		if err := srv.Serve(ctx, ln); err != nil && ctx.Err() == nil {
			log.Error("relay server", "err", err)
			stop()
		}
	}()
	log.Info("relay listening", "addr", ln.Addr().String(), "source", o.source)

	var mu sync.Mutex // the detector is fed by the source and read by the status loop
	det := burst.New(burst.Config{Ratio: ratio}, srv.Burst)
	sink := func(p []byte) {
		mu.Lock()
		det.Write(p)
		mu.Unlock()
	}

	var (
		tuner    atomic.Value
		up       atomic.Bool
		restarts atomic.Uint64
	)
	tuner.Store("")
	var sup *source.Supervisor
	if !strings.HasPrefix(o.source, "file:") {
		stream := source.Radio{RTLSDRPath: o.rtlSDR, Device: o.device, FrequencyHz: frequencyHz, SampleRate: sampleRate, GainDB: o.gain, PPM: o.ppm}.ForSpec(o.source)
		if stream == nil {
			return fmt.Errorf("unknown -source %q", o.source)
		}
		sup = &source.Supervisor{
			Src: stream, Stall: 10 * time.Second, MinBackoff: 2 * time.Second, MaxBackoff: time.Minute, Log: log,
			OnRestart: func(string) { restarts.Add(1) },
			OnUp:      func(b bool) { up.Store(b) },
			OnInfo: func(k, v string) {
				if k == "tuner" {
					tuner.Store(v)
				}
			},
		}
	}
	go func() {
		const every = 10 * time.Second
		t := time.NewTicker(every)
		defer t.Stop()
		last := time.Now()
		problem := ""
		var badSince time.Time
		var total, sent uint64
		lastLog := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				mu.Lock()
				st := det.Stats()
				mu.Unlock()
				status := relay.Status{
					Seconds: now.Sub(last).Seconds(), Samples: st.Samples, Level: st.Level, Floor: st.Floor,
					Bursts: st.Bursts, Tuner: tuner.Load().(string), SourceUp: up.Load(), Restarts: restarts.Load(),
				}
				last = now
				srv.Status(status)
				total += st.Samples
				sent += st.Bursts

				p := ""
				switch {
				case st.Samples == 0:
					p = "no samples from the radio"
				case st.Level < o.minLevel:
					p = "flat signal: dongle or antenna dead"
				}
				switch {
				case p == "":
					badSince = time.Time{}
				case badSince.IsZero():
					badSince = now
				case sup != nil && o.flatRestart > 0 && now.Sub(badSince) >= o.flatRestart:
					// A stuck dongle sometimes recovers when reopened.
					sup.Restart(p)
					badSince = now
				}
				if p != problem {
					if p != "" {
						log.Error("radio problem", "problem", p, "level", round2(st.Level))
					} else {
						log.Info("radio ok", "level", round2(st.Level), "rate", round2(status.SampleRate()))
					}
					problem = p
				}
				if now.Sub(lastLog) >= time.Hour {
					log.Info("relay summary", "samples", total, "bursts", sent, "decoders", srv.Clients(), "level", round2(st.Level))
					total, sent, lastLog = 0, 0, now
				}
			}
		}
	}()

	if strings.HasPrefix(o.source, "file:") {
		f, err := os.Open(strings.TrimPrefix(o.source, "file:"))
		if err != nil {
			return err
		}
		defer f.Close()
		up.Store(true)
		return source.Copy(ctx, f, sink)
	}
	return sup.Run(ctx, sink)
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

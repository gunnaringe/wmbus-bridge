// Command wmbus-bridge receives a Kamstrup water meter over wireless M-Bus
// with an RTL-SDR dongle and publishes its readings to MQTT with Home
// Assistant discovery and as Prometheus metrics. The dongle is driven by the
// rtl-sdr tools (a local rtl_sdr process or a remote rtl_tcp server); the
// demodulation, decryption and everything after it is Go.
package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/gunnaringe/wmbus-bridge/internal/demod"
	"github.com/gunnaringe/wmbus-bridge/internal/meter"
	"github.com/gunnaringe/wmbus-bridge/internal/relay"
	"github.com/gunnaringe/wmbus-bridge/internal/source"
)

var version = "dev"

type options struct {
	source, device, rtlSDR, record   string
	gain                             float64
	ppm                              int
	minLevel                         float64
	flatRestart                      time.Duration
	meterID, keyFile, driver         string
	stateDir                         string
	mqttURL, topic, availTopic, clid string
	discovery, deviceName            string
	listen                           string
	stale                            time.Duration
	logFrames, burstCheck            bool
}

func main() {
	var o options
	flag.StringVar(&o.source, "source", "rtl_sdr", `I/Q source: "rtl_sdr" (local dongle), "relay://HOST:PORT" (a wmbus-relay sending only bursts), "rtl_tcp://HOST:PORT" (remote rtl_tcp, full stream), "stdin" or "file:PATH" (unsigned 8-bit I/Q at 1.6 Msps, 868.95 MHz)`)
	flag.StringVar(&o.device, "device", "0", "dongle for rtl_sdr: index or serial number")
	flag.StringVar(&o.rtlSDR, "rtl-sdr", "rtl_sdr", "path to the rtl_sdr command")
	flag.Float64Var(&o.gain, "gain", 0, "tuner gain in dB, 0 for automatic")
	flag.IntVar(&o.ppm, "ppm", 0, "frequency correction in ppm")
	flag.Float64Var(&o.minLevel, "min-level", 1.0, "radio noise level (std dev of the raw samples) below which the radio counts as dead")
	flag.DurationVar(&o.flatRestart, "flat-restart", 5*time.Minute, "restart the radio after this long with a dead (flat) signal; 0 disables")
	flag.StringVar(&o.record, "record", "", "also write the raw I/Q to this file (for test fixtures; never commit it)")
	flag.StringVar(&o.meterID, "meter-id", "", "meter id, 8 digits (required)")
	flag.StringVar(&o.keyFile, "key-file", "", "file holding the meter's AES key (32 hex digits, or a key=/aes_key= line); or set WMBUS_KEY")
	flag.StringVar(&o.deviceName, "device-name", "Water meter", "Home Assistant device name (entity ids follow it)")
	flag.StringVar(&o.driver, "model", "flowIQ 2200", "meter model shown in Home Assistant")
	flag.StringVar(&o.discovery, "discovery-prefix", "homeassistant", `Home Assistant MQTT discovery prefix, "" to disable`)
	flag.StringVar(&o.stateDir, "state-dir", "/var/lib/wmbus-bridge", "where compact-frame formats are kept across restarts")
	flag.StringVar(&o.mqttURL, "mqtt", "tcp://localhost:1883", `MQTT broker URL, "" to disable`)
	flag.StringVar(&o.topic, "topic", "wmbus-bridge/{id}/state", "MQTT topic for readings, retained JSON ({id} = meter id)")
	flag.StringVar(&o.availTopic, "availability-topic", "wmbus-bridge/{id}/availability", `retained "online"/"offline"`)
	flag.StringVar(&o.clid, "mqtt-client-id", "wmbus-bridge-{id}", "MQTT client id ({id} = meter id); must be unique on the broker")
	flag.StringVar(&o.listen, "listen", ":9101", `address for /metrics and /healthz, "" to disable`)
	flag.DurationVar(&o.stale, "stale", 15*time.Minute, "exit (and let systemd restart) after this long without a telegram from the meter; 0 disables")
	flag.BoolVar(&o.logFrames, "log-frames", false, "log every CRC-valid frame from any meter (hex, still encrypted)")
	flag.BoolVar(&o.burstCheck, "burst-check", false, "diagnostic: also demodulate only the bursts a relay would send, and log frames that path misses")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	err := run(o, log)
	switch {
	case errors.Is(err, errStale):
		os.Exit(2) // logged by the watchdog; the service manager restarts us
	case err != nil && !errors.Is(err, context.Canceled):
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// errStale ends the bridge when the meter has been silent for -stale.
var errStale = errors.New("no telegram from the meter")

func run(o options, log *slog.Logger) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	err := runCtx(ctx, cancel, o, log)
	if c := context.Cause(ctx); errors.Is(c, errStale) {
		return errStale // after the deferred cleanup in runCtx (offline, flush)
	}
	return err
}

func loadKey(o options) ([]byte, error) {
	if s := os.Getenv("WMBUS_KEY"); s != "" {
		return meter.ParseKey(s)
	}
	if o.keyFile == "" {
		return nil, errors.New("no key: use -key-file or WMBUS_KEY")
	}
	b, err := os.ReadFile(o.keyFile)
	if err != nil {
		return nil, err
	}
	return meter.ParseKey(string(b))
}

func runCtx(parent context.Context, cancel context.CancelCauseFunc, o options, log *slog.Logger) error {
	if len(o.meterID) != 8 {
		return errors.New("-meter-id must be the meter's 8-digit id")
	}
	key, err := loadKey(o)
	if err != nil {
		return err
	}
	dec, err := meter.New(meter.Config{
		ID: o.meterID, Key: key,
		StateFile: filepath.Join(o.stateDir, "formats-"+o.meterID+".json"),
	})
	if err != nil {
		return err
	}
	topic := strings.ReplaceAll(o.topic, "{id}", o.meterID)
	avail := strings.ReplaceAll(o.availTopic, "{id}", o.meterID)
	radioTopic := path.Join(path.Dir(topic), "radio")

	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()

	m := newMetrics(o.meterID)
	m.formats.Set(float64(dec.KnownFormats()))
	started := time.Now()

	var pub *publisher
	if o.mqttURL != "" {
		var disc map[string][]byte
		if o.discovery != "" {
			disc = discoveryMessages(o.discovery, o.meterID, o.deviceName, o.driver, topic, radioTopic, avail)
		}
		pub = newPublisher(o, avail, disc, m, log)
		defer pub.close()
	}
	if o.listen != "" {
		go serveHTTP(o.listen, m, func() bool {
			last := m.lastSeen()
			if last.IsZero() {
				last = started
			}
			return o.stale <= 0 || time.Since(last) < o.stale
		}, log)
	}

	// Frames come from the demodulator on the source goroutine; decode them there.
	recent := map[string]time.Time{}
	onFrame := func(f demod.Frame) {
		crc := "ok"
		if !f.CRCOK {
			crc = "bad"
		}
		m.frames.WithLabelValues(f.Mode, crc, f.Algorithm).Inc()
		if !f.CRCOK {
			return
		}
		// Both clock recoveries usually find the same frame; handle it once.
		k := string(f.Data)
		now := time.Now()
		if t, ok := recent[k]; ok && now.Sub(t) < 5*time.Second {
			return
		}
		for kk, t := range recent {
			if now.Sub(t) > 10*time.Second {
				delete(recent, kk)
			}
		}
		recent[k] = now
		if o.logFrames {
			log.Info("frame", "mode", f.Mode, "rssi", f.RSSI, "hex", hex.EncodeToString(f.Data))
		}
		r, err := dec.Decode(f.Data, now)
		if se := (*meter.SaveError)(nil); errors.As(err, &se) {
			log.Warn("reading decoded, but the learned formats were not saved (check -state-dir)", "err", se.Err)
			err = nil
		}
		switch {
		case errors.Is(err, meter.ErrOtherMeter):
			m.telegrams.WithLabelValues("other_meter").Inc()
			return
		case errors.Is(err, meter.ErrFormatUnknown):
			m.telegrams.WithLabelValues("format_unknown").Inc()
			log.Info("compact frame before any full frame; waiting for a full frame")
			return
		case err != nil:
			m.telegrams.WithLabelValues("error").Inc()
			log.Warn("decode failed (wrong key?)", "err", err)
			return
		}
		m.telegrams.WithLabelValues("decoded").Inc()
		r.RSSI = f.RSSI
		m.observe(r, now)
		m.formats.Set(float64(dec.KnownFormats()))
		log.Info("reading", "total_m3", deref(r.TotalM3), "flow_m3h", deref(r.FlowM3h), "status", r.Status, "frame", r.Frame, "rssi", f.RSSI)
		if pub != nil {
			pub.publish(topic, r)
		}
	}
	var check *burstCheck
	if o.burstCheck {
		check = newBurstCheck(log)
		go check.report(ctx)
	}
	dm := demod.New(func(f demod.Frame) {
		if check != nil && f.CRCOK {
			check.full(f.Data)
		}
		onFrame(f)
	})

	var w io.Writer = dm
	if o.record != "" {
		rf, err := os.Create(o.record)
		if err != nil {
			return err
		}
		defer rf.Close()
		bw := bufio.NewWriterSize(rf, 1<<20)
		defer bw.Flush()
		w = io.MultiWriter(dm, bw)
	}

	if o.stale > 0 {
		go watchdog(ctx, cancel, o.stale, started, m, log)
	}

	var health source.Health
	sink := func(p []byte) {
		w.Write(p)
		health.Add(p)
		if check != nil {
			check.write(p)
		}
		m.samples.Add(float64(len(p) / 2))
	}

	var sup *source.Supervisor
	stream := radioStreamer(o)
	stall := 10 * time.Second
	relayMode := strings.HasPrefix(o.source, "relay://")
	if relayMode {
		// Only bursts and a status every 10 s arrive; the relay measures
		// the radio and the bridge takes its numbers.
		stream = &relay.Client{Addr: strings.TrimPrefix(o.source, "relay://"), OnStatus: func(st relay.Status) {
			health.Report(source.Window{SampleRate: st.SampleRate(), Level: st.Level}, time.Now())
			// The relay's own rtl_sdr, not just the connection to the relay.
			m.sourceUp.Set(b2f(st.SourceUp))
			if st.Dropped > 0 {
				log.Warn("relay dropped bursts for this decoder (network too slow?)", "dropped", st.Dropped)
			}
		}}
		stall = 30 * time.Second
	}
	if stream != nil {
		sup = &source.Supervisor{
			Src: stream, Stall: stall, MinBackoff: 2 * time.Second, MaxBackoff: time.Minute, Log: log,
			OnRestart: func(reason string) { m.restarts.WithLabelValues(reason).Inc() },
			OnUp: func(up bool) {
				// For a relay, OnStatus reports the dongle; only a lost
				// connection is known here.
				if !relayMode || !up {
					m.sourceUp.Set(b2f(up))
				}
			},
			OnInfo: func(k, v string) {
				if k == "tuner" {
					m.tuner.Reset()
					m.tuner.WithLabelValues(v).Set(1)
				}
			},
		}
	}
	go watchHealth(ctx, &health, o, sup, pub, radioTopic, m, log)

	switch {
	case sup != nil:
		return sup.Run(ctx, sink)
	case o.source == "stdin":
		return source.Copy(ctx, os.Stdin, sink)
	case strings.HasPrefix(o.source, "file:"):
		f, err := os.Open(strings.TrimPrefix(o.source, "file:"))
		if err != nil {
			return err
		}
		defer f.Close()
		return source.Copy(ctx, f, sink)
	}
	return fmt.Errorf("unknown -source %q", o.source)
}

// radioStreamer is the dongle source for -source rtl_sdr or rtl_tcp://, or nil.
func radioStreamer(o options) source.Streamer {
	return source.Radio{RTLSDRPath: o.rtlSDR, Device: o.device, FrequencyHz: demod.Frequency, SampleRate: demod.SampleRate, GainDB: o.gain, PPM: o.ppm}.ForSpec(o.source)
}

// radioStatus is published retained on <base>/radio for Home Assistant.
type radioStatus struct {
	OK          bool    `json:"ok"`
	Problem     string  `json:"problem,omitempty"`
	Level       float64 `json:"level"`
	ReceivedPct float64 `json:"received_pct"`
}

// watchHealth measures the sample stream every 10 s. A flat signal (dead
// stick or antenna) or no samples at all is a radio problem: it is logged,
// exported, sent to Home Assistant, and after -flat-restart the radio is
// restarted in case it is only stuck.
func watchHealth(ctx context.Context, h *source.Health, o options, sup *source.Supervisor, pub *publisher, radioTopic string, m *metrics, log *slog.Logger) {
	const every = 10 * time.Second
	t := time.NewTicker(every)
	defer t.Stop()
	h.Take(time.Now())
	var (
		lastProblem string
		badSince    time.Time
		lastPub     time.Time
		slowWarned  bool
	)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			w := h.Take(now)
			pct := 100 * w.SampleRate / demod.SampleRate
			m.level.Set(w.Level)
			m.rate.Set(w.SampleRate)
			problem := ""
			switch {
			case w.SampleRate == 0:
				problem = "no samples from the radio"
			case w.Level < o.minLevel:
				problem = "flat signal: dongle or antenna dead"
			}
			if problem == "" {
				m.radioOK.Set(1)
				badSince = time.Time{}
			} else {
				m.radioOK.Set(0)
				if badSince.IsZero() {
					badSince = now
				}
			}
			if problem != lastProblem {
				if problem != "" {
					log.Error("radio problem", "problem", problem, "level", round(w.Level), "received_pct", round(pct))
				} else {
					log.Info("radio ok", "level", round(w.Level), "received_pct", round(pct))
				}
			}
			// Losing samples (slow CPU, slow network to rtl_tcp) costs telegrams.
			if slow := w.SampleRate > 0 && pct < 95; slow != slowWarned {
				slowWarned = slow
				if slow {
					log.Warn("radio delivers fewer samples than it should; telegrams will be lost", "received_pct", round(pct))
				} else {
					log.Info("radio sample rate back to normal", "received_pct", round(pct))
				}
			}
			if problem != "" && sup != nil && o.flatRestart > 0 && now.Sub(badSince) >= o.flatRestart {
				sup.Restart(problem)
				badSince = now
			}
			if pub != nil && (problem != lastProblem || now.Sub(lastPub) >= time.Minute) {
				b, _ := json.Marshal(radioStatus{OK: problem == "", Problem: problem, Level: round(w.Level), ReceivedPct: round(pct)})
				pub.publishRaw(radioTopic, b)
				lastPub = now
			}
			lastProblem = problem
		}
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func round(f float64) float64 { return math.Round(f*100) / 100 }

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func watchdog(ctx context.Context, cancel context.CancelCauseFunc, stale time.Duration, started time.Time, m *metrics, log *slog.Logger) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			last := m.lastSeen()
			if last.IsZero() {
				last = started
			}
			if time.Since(last) > stale {
				log.Error("no telegram from the meter; exiting so the service manager restarts the radio", "since", last.Format(time.RFC3339), "stale", stale)
				cancel(errStale)
				return
			}
		}
	}
}

// --- MQTT ---

type publisher struct {
	c     mqtt.Client
	avail string
	m     *metrics
	log   *slog.Logger
}

func newPublisher(o options, avail string, discovery map[string][]byte, m *metrics, log *slog.Logger) *publisher {
	p := &publisher{avail: avail, m: m, log: log}
	opts := mqtt.NewClientOptions().
		AddBroker(o.mqttURL).
		SetClientID(strings.ReplaceAll(o.clid, "{id}", o.meterID)).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(10*time.Second).
		SetMaxReconnectInterval(time.Minute).
		SetWill(avail, "offline", 1, true).
		SetOnConnectHandler(func(c mqtt.Client) {
			m.mqttUp.Set(1)
			log.Info("mqtt connected", "broker", o.mqttURL)
			// (Re)announce the entities on every connect, so a broker that lost
			// its retained messages still gets them.
			for t, b := range discovery {
				c.Publish(t, 1, true, b)
			}
			c.Publish(avail, 1, true, "online")
		}).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			m.mqttUp.Set(0)
			log.Warn("mqtt connection lost", "err", err)
		})
	p.c = mqtt.NewClient(opts)
	p.c.Connect() // retries in the background
	return p
}

func (p *publisher) publish(topic string, r *meter.Reading) {
	b, _ := json.Marshal(r)
	p.publishRaw(topic, b)
}

func (p *publisher) publishRaw(topic string, b []byte) {
	// Retained, so Home Assistant gets the last reading after its own restart.
	tok := p.c.Publish(topic, 1, true, b)
	go func() {
		if !tok.WaitTimeout(10*time.Second) || tok.Error() != nil {
			p.m.mqttErrors.Inc()
			p.log.Warn("mqtt publish failed", "topic", topic, "err", tok.Error())
		}
	}()
}

func (p *publisher) close() {
	if p.c.IsConnected() {
		p.c.Publish(p.avail, 1, true, "offline").WaitTimeout(2 * time.Second)
	}
	p.c.Disconnect(500)
}

// --- metrics ---

type metrics struct {
	reg                             *prometheus.Registry
	frames, telegrams               *prometheus.CounterVec
	samples, mqttErrors             prometheus.Counter
	mqttUp, formats                 prometheus.Gauge
	sourceUp, level, rate, radioOK  prometheus.Gauge
	restarts                        *prometheus.CounterVec
	tuner                           *prometheus.GaugeVec
	last, total, target, flow, rssi prometheus.Gauge
	temp, statusFlag                *prometheus.GaugeVec
	mu                              sync.Mutex
	lastAt                          time.Time
}

func newMetrics(id string) *metrics {
	c := prometheus.Labels{"meter_id": id}
	m := &metrics{
		reg:        prometheus.NewRegistry(),
		frames:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "wmbus_frames_total", Help: "Frames found by the demodulator, any meter."}, []string{"mode", "crc", "algorithm"}),
		telegrams:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "wmbus_telegrams_total", Help: "CRC-valid telegrams by decode result.", ConstLabels: c}, []string{"result"}),
		samples:    prometheus.NewCounter(prometheus.CounterOpts{Name: "wmbus_iq_samples_total", Help: "Complex I/Q samples processed."}),
		mqttErrors: prometheus.NewCounter(prometheus.CounterOpts{Name: "wmbus_mqtt_publish_errors_total", Help: "Failed MQTT publishes."}),
		sourceUp:   prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_source_up", Help: "1 while samples flow from the radio source."}),
		restarts:   prometheus.NewCounterVec(prometheus.CounterOpts{Name: "wmbus_source_restarts_total", Help: "Radio source restarts by reason (exit, stall, requested)."}, []string{"reason"}),
		level:      prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_radio_level", Help: "Noise level of the raw samples (std dev); near 0.5 means a dead dongle or antenna."}),
		rate:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_radio_sample_rate_hz", Help: "Complex samples per second actually received (should be 1.6e6)."}),
		radioOK:    prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_radio_ok", Help: "1 when samples arrive and the signal is not flat."}),
		tuner:      prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "wmbus_radio_tuner_info", Help: "Tuner reported by the radio source."}, []string{"tuner"}),
		mqttUp:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_mqtt_connected", Help: "1 when connected to the MQTT broker."}),
		formats:    prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_known_formats", Help: "Compact-frame formats known (0 means compact frames cannot be read yet)."}),
		last:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_last_telegram_timestamp_seconds", Help: "Unix time of the last decoded telegram from the meter.", ConstLabels: c}),
		total:      prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_meter_total_m3", Help: "Total volume.", ConstLabels: c}),
		target:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_meter_target_m3", Help: "Volume at the start of the month.", ConstLabels: c}),
		flow:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_meter_flow_m3h", Help: "Current flow.", ConstLabels: c}),
		rssi:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "wmbus_meter_rssi", Help: "Signal amplitude of the last telegram (rtl-wmbus scale).", ConstLabels: c}),
		temp:       prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "wmbus_meter_temperature_celsius", Help: "Temperatures reported by the meter.", ConstLabels: c}, []string{"kind"}),
		statusFlag: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "wmbus_meter_status", Help: "1 when the meter reports this info code.", ConstLabels: c}, []string{"flag"}),
	}
	m.reg.MustRegister(m.frames, m.telegrams, m.samples, m.mqttErrors, m.mqttUp, m.formats,
		m.sourceUp, m.restarts, m.level, m.rate, m.radioOK, m.tuner,
		m.last, m.total, m.target, m.flow, m.rssi, m.temp, m.statusFlag,
		prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "wmbus_build_info", Help: "Build version.", ConstLabels: prometheus.Labels{"version": version}}, func() float64 { return 1 }))
	for _, f := range []string{"DRY", "REVERSE", "LEAK", "BURST"} {
		m.statusFlag.WithLabelValues(f)
	}
	return m
}

func (m *metrics) lastSeen() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastAt
}

func (m *metrics) observe(r *meter.Reading, now time.Time) {
	m.mu.Lock()
	m.lastAt = now
	m.mu.Unlock()
	m.last.Set(float64(now.Unix()))
	m.rssi.Set(float64(r.RSSI))
	set := func(g prometheus.Gauge, v *float64) {
		if v != nil {
			g.Set(*v)
		}
	}
	set(m.total, r.TotalM3)
	set(m.target, r.TargetM3)
	set(m.flow, r.FlowM3h)
	set(m.temp.WithLabelValues("flow_min"), r.MinFlowTemperatureC)
	set(m.temp.WithLabelValues("flow_max"), r.MaxFlowTemperatureC)
	set(m.temp.WithLabelValues("external_min"), r.MinExternalTemperatureC)
	for _, f := range []string{"DRY", "REVERSE", "LEAK", "BURST"} {
		v := 0.0
		if strings.Contains(r.Status, f) {
			v = 1
		}
		m.statusFlag.WithLabelValues(f).Set(v)
	}
}

func serveHTTP(addr string, m *metrics, healthy func() bool, log *slog.Logger) {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !healthy() {
			http.Error(w, "no recent telegram from the meter", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Error("http server", "err", err)
	}
}

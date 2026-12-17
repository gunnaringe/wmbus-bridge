package source

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeRTLSDR writes a script that behaves like rtl_sdr: tuner line on
// stderr, samples on stdout, then whatever tail says (exit or hang).
func fakeRTLSDR(t *testing.T, tail string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rtl_sdr")
	script := "#!/bin/sh\necho \"$@\" >> \"$0.args\"\necho 'Found Fitipower FC0012 tuner' >&2\nhead -c 4096 /dev/zero\n" + tail + "\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func runFor(t *testing.T, s *Supervisor, d time.Duration) (bytes int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var n atomic.Int64
	s.Run(ctx, func(p []byte) { n.Add(int64(len(p))) })
	return n.Load()
}

func TestRTLSDRRestartsOnExit(t *testing.T) {
	path := fakeRTLSDR(t, "echo 'No supported devices found.' >&2; exit 1")
	var mu sync.Mutex
	reasons := map[string]int{}
	tuner := ""
	s := &Supervisor{
		Src:        &RTLSDR{Path: path, Device: "00000001", FrequencyHz: 868950000, SampleRate: 1600000, GainDB: 19.2, PPM: 3},
		MinBackoff: 20 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Log: quietLog(),
		OnRestart: func(r string) { mu.Lock(); reasons[r]++; mu.Unlock() },
		OnInfo:    func(k, v string) { mu.Lock(); tuner = v; mu.Unlock() },
	}
	n := runFor(t, s, 500*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if reasons["exit"] < 2 {
		t.Errorf("restarts = %v, want several exits", reasons)
	}
	if n < 2*4096 {
		t.Errorf("got %d bytes, want samples from every run", n)
	}
	if tuner != "Fitipower FC0012" {
		t.Errorf("tuner = %q", tuner)
	}
	args, _ := os.ReadFile(path + ".args")
	first := strings.SplitN(string(args), "\n", 2)[0]
	if want := "-d 00000001 -f 868950000 -s 1600000 -g 19.2 -p 3 -"; first != want {
		t.Errorf("args = %q, want %q", first, want)
	}
}

func TestRTLSDRStall(t *testing.T) {
	// Samples, then silence while the process stays alive: the old Pi's
	// failure mode. The supervisor must kill and restart it.
	path := fakeRTLSDR(t, "exec sleep 60")
	var stalls atomic.Int32
	s := &Supervisor{
		Src: &RTLSDR{Path: path}, Stall: 150 * time.Millisecond,
		MinBackoff: 10 * time.Millisecond, MaxBackoff: 10 * time.Millisecond, Log: quietLog(),
		OnRestart: func(r string) {
			if r == "stall" {
				stalls.Add(1)
			}
		},
	}
	runFor(t, s, time.Second)
	if stalls.Load() < 2 {
		t.Errorf("stall restarts = %d, want at least 2", stalls.Load())
	}
}

func TestRTLTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cmds := make(chan [5]byte, 32)
	var conns atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				hdr := []byte("RTL0\x00\x00\x00\x02\x00\x00\x00\x05") // FC0012
				c.Write(hdr)
				// The client sends sample rate, frequency, gain mode, gain.
				for range 4 {
					var b [5]byte
					if _, err := io.ReadFull(c, b[:]); err != nil {
						return
					}
					select {
					case cmds <- b:
					default:
					}
				}
				c.Write(make([]byte, 10000))
				// then close: the client must reconnect
			}(c)
		}
	}()
	var tuner atomic.Value
	s := &Supervisor{
		Src:        &RTLTCP{Addr: ln.Addr().String(), FrequencyHz: 868950000, SampleRate: 1600000, GainDB: 19.2},
		MinBackoff: 20 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Log: quietLog(),
		OnInfo: func(k, v string) { tuner.Store(v) },
	}
	n := runFor(t, s, 400*time.Millisecond)
	if conns.Load() < 2 {
		t.Errorf("connections = %d, want a reconnect", conns.Load())
	}
	if n < 20000 {
		t.Errorf("got %d bytes", n)
	}
	if tuner.Load() != "Fitipower FC0012" {
		t.Errorf("tuner = %v", tuner.Load())
	}
	got := map[byte]uint32{}
	for len(cmds) > 0 {
		c := <-cmds
		got[c[0]] = binary.BigEndian.Uint32(c[1:])
	}
	want := map[byte]uint32{cmdSampleRate: 1600000, cmdFrequency: 868950000, cmdGainMode: 1, cmdGain: 192}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("command %#x = %d, want %d", k, got[k], v)
		}
	}
}

func TestHealth(t *testing.T) {
	var h Health
	start := time.Now()
	h.Take(start)
	// What the dead stick delivered: only 127 and 128.
	flat := make([]byte, 1_600_000)
	for i := range flat {
		flat[i] = 127 + byte(i%5/4)
	}
	h.Add(flat)
	w := h.Take(start.Add(time.Second))
	if w.Level > 0.6 {
		t.Errorf("flat level = %.2f, want < 0.6", w.Level)
	}
	if w.SampleRate != 800_000 {
		t.Errorf("rate = %.0f, want 800000", w.SampleRate)
	}
	// What the working stick delivered at 868.95 MHz: spread over ~±8.
	r := rand.New(rand.NewPCG(1, 2))
	noisy := make([]byte, 100_000)
	for i := range noisy {
		noisy[i] = byte(127 + r.NormFloat64()*4)
	}
	h.Add(noisy)
	if w := h.Take(start.Add(2 * time.Second)); w.Level < 3 {
		t.Errorf("noisy level = %.2f, want about 4", w.Level)
	}
}

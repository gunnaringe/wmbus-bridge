package relay

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/gunnaringe/wmbus-bridge/internal/burst"
)

func TestServerToClient(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Log: log}
	go srv.Serve(ctx, ln)

	var mu sync.Mutex
	var got [][]byte
	var statuses []Status
	tuner := ""
	c := &Client{Addr: ln.Addr().String(), OnStatus: func(s Status) {
		mu.Lock()
		statuses = append(statuses, s)
		mu.Unlock()
	}}
	go c.Stream(ctx, func(p []byte) {
		mu.Lock()
		defer mu.Unlock()
		if len(p) > 0 && &p[0] != &burst.Gap[0] {
			got = append(got, append([]byte(nil), p...))
		}
	}, func(k, v string) { tuner = v })

	for srv.Clients() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	srv.Burst([]byte{1, 2, 3, 4})
	srv.Status(Status{Seconds: 10, Samples: 16_000_000, Level: 22.5, Tuner: "Fitipower FC0012", SourceUp: true})
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		done := len(statuses) > 0
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || string(got[0]) != "\x01\x02\x03\x04" {
		t.Errorf("bursts = %v", got)
	}
	if len(statuses) != 1 || statuses[0].SampleRate() != 1_600_000 || statuses[0].Level != 22.5 {
		t.Errorf("status = %+v", statuses)
	}
	if tuner != "Fitipower FC0012" {
		t.Errorf("tuner = %q", tuner)
	}
}

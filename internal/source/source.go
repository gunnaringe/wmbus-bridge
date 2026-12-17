// Package source delivers raw I/Q samples (unsigned 8-bit, interleaved I/Q)
// from the radio to the demodulator.
//
// The radio itself is driven by the rtl-sdr C tools (librtlsdr), which know
// every common RTL2832U tuner: either a local rtl_sdr process or a remote
// rtl_tcp server. This package supervises them: it restarts a source that
// exits, fails or stalls, with backoff, and reports why.
package source

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Streamer streams samples into sink until ctx ends or the stream fails. It
// returns a non-nil error describing why the stream ended. info is called
// with facts about the radio (for example the tuner name) when known.
type Streamer interface {
	Name() string
	Stream(ctx context.Context, sink func([]byte), info func(key, value string)) error
}

// ErrStall is the cancel cause when no samples arrived within Supervisor.Stall.
var ErrStall = errors.New("no samples")

// Supervisor runs a Streamer forever, restarting it when it ends.
type Supervisor struct {
	Src        Streamer
	Stall      time.Duration // restart when no samples arrive this long (0 = never)
	MinBackoff time.Duration // first wait before a restart
	MaxBackoff time.Duration
	Log        *slog.Logger

	// OnRestart is called with a short reason ("exit", "stall", "requested")
	// each time the source is restarted. OnUp is called with true when
	// samples start flowing and false when the stream ends. OnInfo receives
	// the streamer's facts. All optional.
	OnRestart func(reason string)
	OnUp      func(bool)
	OnInfo    func(key, value string)

	mu     sync.Mutex
	cancel context.CancelCauseFunc
}

// ErrRequested is the cancel cause for Restart.
var ErrRequested = errors.New("restart requested")

// Restart ends the current stream; Run starts it again.
func (s *Supervisor) Restart(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel(fmt.Errorf("%w: %s", ErrRequested, why))
	}
}

// Run streams into sink until ctx ends.
func (s *Supervisor) Run(ctx context.Context, sink func([]byte)) error {
	minB, maxB := s.MinBackoff, s.MaxBackoff
	if minB <= 0 {
		minB = 2 * time.Second
	}
	if maxB < minB {
		maxB = time.Minute
	}
	backoff := minB
	for {
		started := time.Now()
		got, err := s.once(ctx, sink)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason := "exit"
		switch {
		case errors.Is(err, ErrStall):
			reason = "stall"
		case errors.Is(err, ErrRequested):
			reason = "requested"
		}
		// A stream that ran properly for a while starts over with a short wait.
		if got && time.Since(started) > time.Minute {
			backoff = minB
		}
		s.Log.Warn("radio source ended; restarting", "source", s.Src.Name(), "reason", reason, "err", err, "wait", backoff)
		if s.OnRestart != nil {
			s.OnRestart(reason)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxB)
	}
}

// once runs one stream and reports whether any samples arrived.
func (s *Supervisor) once(parent context.Context, sink func([]byte)) (bool, error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
	}()

	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	var got atomic.Bool
	if s.Stall > 0 {
		go func() {
			t := time.NewTicker(min(s.Stall/4, time.Second))
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if time.Since(time.Unix(0, last.Load())) > s.Stall {
						cancel(fmt.Errorf("%w for %s", ErrStall, s.Stall))
						return
					}
				}
			}
		}()
	}
	info := func(k, v string) {
		s.Log.Info("radio", "source", s.Src.Name(), k, v)
		if s.OnInfo != nil {
			s.OnInfo(k, v)
		}
	}
	err := s.Src.Stream(ctx, func(p []byte) {
		last.Store(time.Now().UnixNano())
		if !got.Swap(true) {
			s.Log.Info("radio samples flowing", "source", s.Src.Name())
			if s.OnUp != nil {
				s.OnUp(true)
			}
		}
		sink(p)
	}, info)
	if got.Load() && s.OnUp != nil {
		s.OnUp(false)
	}
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) {
		err = c // stall or requested restart explains the end better
	}
	if err == nil {
		err = errors.New("stream ended")
	}
	return got.Load(), err
}

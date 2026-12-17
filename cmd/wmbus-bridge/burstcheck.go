package main

import (
	"context"
	"encoding/hex"
	"log/slog"
	"sync"
	"time"

	"github.com/gunnaringe/wmbus-bridge/internal/burst"
	"github.com/gunnaringe/wmbus-bridge/internal/demod"
)

// burstCheck runs the relay's burst detector next to the full demodulator
// and reports frames that demodulating only the bursts would miss. Used to
// tune and trust the relay before a radio machine sends only bursts.
type burstCheck struct {
	log                 *slog.Logger
	det                 *burst.Detector
	dm                  *demod.Demodulator
	mu                  sync.Mutex
	fromFull, fromBurst map[string]time.Time
	kept, total         uint64
	nFull, nBurst, miss int
}

func newBurstCheck(log *slog.Logger) *burstCheck {
	c := &burstCheck{log: log, fromFull: map[string]time.Time{}, fromBurst: map[string]time.Time{}}
	// Called from c.det.Write, so c.mu is already held.
	c.dm = demod.New(func(f demod.Frame) {
		if f.CRCOK {
			c.fromBurst[string(f.Data)] = time.Now()
		}
	})
	c.det = burst.New(burst.Config{}, func(b []byte) {
		c.kept += uint64(len(b))
		c.dm.Write(b)
		c.dm.Write(burst.Gap)
	})
	return c
}

func (c *burstCheck) write(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total += uint64(len(p))
	c.det.Write(p)
}

func (c *burstCheck) full(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, seen := c.fromFull[string(data)]; !seen {
		c.fromFull[string(data)] = time.Now()
	}
}

func (c *burstCheck) report(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			c.mu.Lock()
			for k, at := range c.fromFull {
				if now.Sub(at) < 3*time.Second {
					continue // the burst path finishes a little later
				}
				c.nFull++
				if _, ok := c.fromBurst[k]; ok {
					c.nBurst++
				} else {
					c.miss++
					c.log.Warn("burst check: frame missed by the burst path", "hex", hex.EncodeToString([]byte(k))[:24])
				}
				delete(c.fromFull, k)
			}
			for k, at := range c.fromBurst {
				if now.Sub(at) > time.Minute {
					delete(c.fromBurst, k)
				}
			}
			if now.Sub(last) >= time.Minute {
				st := c.det.Stats()
				c.log.Info("burst check", "frames_full", c.nFull, "frames_burst", c.nBurst, "missed", c.miss,
					"bursts_per_min", st.Bursts, "kept_pct", round(100*float64(c.kept)/float64(max(c.total, 1))),
					"floor", round(st.Floor), "level", round(st.Level))
				c.kept, c.total = 0, 0
				last = now
			}
			c.mu.Unlock()
		}
	}
}

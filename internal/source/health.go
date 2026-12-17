package source

import (
	"math"
	"sync"
	"time"
)

// Health watches the raw samples: how many arrive per second, and how much
// they vary. A dead stick or antenna still streams at full rate, but every
// sample sits at the ADC midpoint (127/128): the noise level collapses.
// That is how the old setup failed silently for months.
type Health struct {
	mu    sync.Mutex
	start time.Time
	n     int64 // bytes in this window
	// A relay measures the radio itself and reports it; its numbers win
	// while they are fresh.
	reported   Window
	reportedAt time.Time
	// A histogram of byte values is cheaper than float math per byte.
	hist [256]int64
}

// Window is a finished measurement.
type Window struct {
	SampleRate float64 // complex samples per second
	Level      float64 // standard deviation of the raw 8-bit values
}

// Add is the sink wrapper; call it with every chunk of samples.
func (h *Health) Add(p []byte) {
	h.mu.Lock()
	for _, b := range p {
		h.hist[b]++
	}
	h.n += int64(len(p))
	h.mu.Unlock()
}

// Report sets the radio's state as measured elsewhere (by a relay).
func (h *Health) Report(w Window, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reported, h.reportedAt = w, now
}

// Take ends the current window and starts a new one.
func (h *Health) Take(now time.Time) Window {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.reportedAt.IsZero() && now.Sub(h.reportedAt) < 25*time.Second {
		h.start, h.n, h.hist = now, 0, [256]int64{}
		return h.reported
	}
	var w Window
	if !h.start.IsZero() {
		if d := now.Sub(h.start).Seconds(); d > 0 {
			w.SampleRate = float64(h.n) / 2 / d
		}
	}
	if h.n > 0 {
		var sum, sumSq float64
		for v, c := range h.hist {
			f := float64(v)
			sum += f * float64(c)
			sumSq += f * f * float64(c)
		}
		mean := sum / float64(h.n)
		w.Level = math.Sqrt(max(sumSq/float64(h.n)-mean*mean, 0))
	}
	h.start = now
	h.n = 0
	h.hist = [256]int64{}
	return w
}

// Package burst finds the short stretches of radio signal in an I/Q stream.
//
// A wM-Bus meter transmits for about 10 ms every minute or two; the rest is
// noise. A small radio machine (a Pi Zero W next to the meter) cannot afford
// to demodulate 1.6 Msps itself, and sending the whole stream over Wi-Fi
// costs 26 Mbit/s. Measuring the power of each block is cheap, so the radio
// machine keeps only the blocks that stand out from the noise floor, with
// margin before and after, and sends those to the decoder.
package burst

import "math"

// BlockBytes is the unit of detection: 256 complex samples, 160 µs at 1.6 Msps.
const BlockBytes = 512

// Config tunes the detector. Zero values take the defaults.
type Config struct {
	// Ratio: a block whose power exceeds the noise floor by this factor
	// starts a burst. Default 1.5. Block power here is the mean of |x-127.5|,
	// which for pure noise varies only a few percent between blocks.
	Ratio float64
	// PreBlocks of history are sent before the trigger (default 32, 5 ms),
	// HangBlocks quiet blocks end a burst (default 32), MaxBlocks caps one
	// burst (default 3125, 0.5 s; a wM-Bus frame is at most ~25 ms).
	PreBlocks, HangBlocks, MaxBlocks int
}

func (c *Config) defaults() {
	if c.Ratio <= 0 {
		c.Ratio = 1.5
	}
	if c.PreBlocks <= 0 {
		c.PreBlocks = 32
	}
	if c.HangBlocks <= 0 {
		c.HangBlocks = 32
	}
	if c.MaxBlocks <= 0 {
		c.MaxBlocks = 3125
	}
}

var absTab = func() (t [256]uint16) {
	for i := range t {
		d := 2*i - 255 // 2*|x-127.5|, in integers
		if d < 0 {
			d = -d
		}
		t[i] = uint16(d)
	}
	return
}()

// Detector consumes I/Q bytes and calls emit with each burst. The slice
// passed to emit is only valid during the call.
type Detector struct {
	cfg  Config
	emit func(iq []byte)

	partial []byte // an unfinished block
	ring    []byte // the last PreBlocks blocks, oldest first after rotation
	ringPos int    // next block slot to overwrite
	ringN   int    // blocks in the ring

	floor  float64 // noise floor, block power units (sum of absTab over a block)
	warm   int     // blocks seen; no triggering until the floor settles
	in     bool
	quiet  int
	burst  []byte
	bPower float64 // sum of block powers since the trigger
	bCount int     // blocks since the trigger

	// statistics since the last Stats call
	statSum   uint64
	statBytes uint64
	bursts    uint64
}

func New(cfg Config, emit func(iq []byte)) *Detector {
	cfg.defaults()
	return &Detector{
		cfg:     cfg,
		emit:    emit,
		partial: make([]byte, 0, BlockBytes),
		ring:    make([]byte, cfg.PreBlocks*BlockBytes),
	}
}

const warmBlocks = 64

// Write feeds I/Q bytes. It never fails.
func (d *Detector) Write(p []byte) (int, error) {
	n := len(p)
	if len(d.partial) > 0 {
		k := min(BlockBytes-len(d.partial), len(p))
		d.partial = append(d.partial, p[:k]...)
		p = p[k:]
		if len(d.partial) == BlockBytes {
			d.block(d.partial)
			d.partial = d.partial[:0]
		}
	}
	for len(p) >= BlockBytes {
		d.block(p[:BlockBytes])
		p = p[BlockBytes:]
	}
	d.partial = append(d.partial, p...)
	return n, nil
}

func (d *Detector) block(b []byte) {
	var s uint32
	for _, x := range b {
		s += uint32(absTab[x])
	}
	d.statSum += uint64(s)
	d.statBytes += BlockBytes
	p := float64(s)

	if d.in {
		d.burst = append(d.burst, b...)
		d.bPower += p
		d.bCount++
		if p > d.floor*d.cfg.Ratio {
			d.quiet = 0
		} else {
			d.quiet++
		}
		if d.quiet >= d.cfg.HangBlocks || d.bCount >= d.cfg.MaxBlocks {
			if d.bCount >= d.cfg.MaxBlocks {
				// Signal that never ends is the new background (interference,
				// a changed gain): take it as the floor instead of
				// triggering forever.
				d.floor = d.bPower / float64(d.bCount)
			}
			d.bursts++
			d.emit(d.burst)
			d.in = false
			d.burst = d.burst[:0]
			d.ringN, d.ringPos = 0, 0
		}
		return
	}

	if d.warm < warmBlocks {
		d.warm++
		d.floor += (p - d.floor) / float64(d.warm) // plain mean while warming up
	} else if p > d.floor*d.cfg.Ratio {
		d.in = true
		d.quiet = 0
		d.bPower = p
		d.bCount = 1
		// history first, oldest block first
		for i := range d.ringN {
			slot := (d.ringPos - d.ringN + i + d.cfg.PreBlocks) % d.cfg.PreBlocks
			d.burst = append(d.burst, d.ring[slot*BlockBytes:(slot+1)*BlockBytes]...)
		}
		d.burst = append(d.burst, b...)
		return
	} else {
		d.floor += (p - d.floor) / 4096 // follows slow changes (~0.7 s)
	}
	copy(d.ring[d.ringPos*BlockBytes:], b)
	d.ringPos = (d.ringPos + 1) % d.cfg.PreBlocks
	d.ringN = min(d.ringN+1, d.cfg.PreBlocks)
}

// Stats is what the detector saw since the previous call.
type Stats struct {
	Samples uint64  // complex samples
	Level   float64 // noise level, as the standard deviation of the raw bytes (Gaussian estimate)
	Floor   float64 // current noise floor in the same units
	Bursts  uint64
}

// Stats returns and resets the statistics.
func (d *Detector) Stats() Stats {
	// mean |x-127.5| = sum/2/bytes; for Gaussian noise std = mean|x| * sqrt(pi/2).
	k := math.Sqrt(math.Pi/2) / 2
	st := Stats{Samples: d.statBytes / 2, Bursts: d.bursts, Floor: d.floor / BlockBytes * k}
	if d.statBytes > 0 {
		st.Level = float64(d.statSum) / float64(d.statBytes) * k
	}
	d.statSum, d.statBytes, d.bursts = 0, 0, 0
	return st
}

// Gap is written to the demodulator between bursts: a few milliseconds of
// silence, so a frame cut off at the end of one burst is dropped and the
// next burst starts from an idle state.
var Gap = func() []byte {
	g := make([]byte, 8192) // 2.6 ms
	for i := range g {
		g[i] = 127
	}
	return g
}()

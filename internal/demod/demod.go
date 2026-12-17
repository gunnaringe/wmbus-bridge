// Copyright (c) 2021 <xael.south@yandex.com> (rtl-wmbus, BSD-2-Clause)
// Go port: Copyright 2026 Gunnar Inge. See NOTICE.

// Package demod turns RTL-SDR IQ samples (unsigned 8-bit, interleaved,
// 1.6 Msps centred on 868.95 MHz) into wireless M-Bus T1 and C1 frames.
// It is a port of the T1/C1 path of rtl-wmbus by Xael South: a moving
// average and decimation by 2, a polar discriminator, a low-pass filter,
// and two independent clock recoveries (run length and time-2) feeding
// one packet decoder each.
package demod

import (
	"math"
	"math/bits"
)

const (
	// SampleRate is the input rate the filters are designed for.
	SampleRate = 1_600_000
	// Frequency is the centre frequency for T1 and C1.
	Frequency = 868_950_000

	decimation = 2

	accessCode     = 0b0101010101010000111101
	accessCodeMask = 0x3FFFFF
	accessCodeErrs = 1

	clockLockThreshold = 2
)

// Demodulator is not safe for concurrent use.
type Demodulator struct {
	mavgI, mavgQ *mavgi
	lp           *firf
	bp           *iirf

	decim        int
	lastI, lastQ float32
	rssi         float32

	// time-2 clock recovery
	oldClockHigh bool
	clockLock    int
	t2Bits       uint32
	t2           packetDecoder

	// run-length clock recovery
	rl rlState

	pending   []byte // an odd trailing byte between Write calls
	samples   uint64
	DisableRL bool
	DisableT2 bool
}

type rlState struct {
	runLength, bitLength, cumErr int
	state                        uint32
	raw, bits                    uint32
	dec                          packetDecoder
}

func (r *rlState) reset() {
	r.runLength, r.bitLength, r.cumErr = 0, 8*256, 0
	r.state, r.raw, r.bits = 0, 0, 0
	r.dec.reset()
}

// New returns a demodulator that calls emit for every frame it finds,
// including frames with CRC errors (see Frame.CRCOK).
func New(emit func(Frame)) *Demodulator {
	d := &Demodulator{
		mavgI: newMAVG(8), mavgQ: newMAVG(8),
		lp: newFIR(lpPostDemod),
		bp: newIIR(bpClockGain, bpClockB, bpClockA),
	}
	d.oldClockHigh = false
	d.t2 = packetDecoder{emit: emit, algo: "t2a"}
	d.rl.dec = packetDecoder{emit: emit, algo: "rla"}
	d.rl.reset()
	return d
}

// Samples returns how many complex input samples have been processed.
func (d *Demodulator) Samples() uint64 { return d.samples }

// Write processes interleaved unsigned 8-bit I/Q bytes. It never fails.
func (d *Demodulator) Write(p []byte) (int, error) {
	n := len(p)
	if len(d.pending) == 1 && len(p) > 0 {
		d.sample(d.pending[0], p[0])
		d.pending = d.pending[:0]
		p = p[1:]
	}
	for len(p) >= 2 {
		d.sample(p[0], p[1])
		p = p[2:]
	}
	if len(p) == 1 {
		d.pending = append(d.pending[:0], p[0])
	}
	return n, nil
}

func (d *Demodulator) sample(bi, bq byte) {
	d.samples++
	i := d.mavgI.step(float32(bi) - 127.5)
	q := d.mavgQ.step(float32(bq) - 127.5)
	d.decim++
	if d.decim < decimation {
		return
	}
	d.decim = 0
	d.chain(i, q)
}

func (d *Demodulator) chain(i, q float32) {
	// Polar discriminator: arg(s * conj(s_last)) / pi.
	re := i*d.lastI + q*d.lastQ
	im := q*d.lastI - i*d.lastQ
	d.lastI, d.lastQ = i, q
	dphi := atan2pi(im, re)

	dphi = d.lp.step(dphi)

	var bit uint32
	if dphi >= 0 {
		bit = bitData
	}

	// RSSI: first-order low pass on the magnitude; the C code passes it on as unsigned.
	mag := float32(math.Sqrt(float64(i*i + q*q)))
	d.rssi = 0.6789*mag + (1-0.6789)*d.rssi
	rssi := uint32(d.rssi)

	if !d.DisableRL {
		d.runLength(bit, rssi)
	}
	if !d.DisableT2 {
		high := d.bp.step(dphi*dphi) >= 0
		switch {
		case high && !d.oldClockHigh:
			d.clockLock = 1
		case high:
			if d.clockLock < clockLockThreshold {
				d.clockLock++
			} else if d.clockLock == clockLockThreshold {
				d.clockLock++
				d.t2Bits = d.t2Bits<<1 | bit
				b := bit
				if bits.OnesCount32((d.t2Bits&accessCodeMask)^accessCode) <= accessCodeErrs {
					b |= bitPreamble
				}
				d.t2.feed(b, rssi)
			}
		}
		d.oldClockHigh = high
	}
}

func (d *Demodulator) runLength(rawBit, rssi uint32) {
	r := &d.rl
	r.raw = r.raw<<1 | rawBit
	state := uint32(deglitch[r.raw&0x3F])
	if r.state == state {
		r.runLength++
		return
	}
	if r.runLength < 5 {
		r.reset()
		r.state, r.runLength = state, 1
		return
	}
	r.runLength *= 256 // fixed point
	half := r.bitLength / 2
	if r.runLength <= half {
		r.reset()
		r.state, r.runLength = state, 1
		return
	}
	n := 0
	for ; r.runLength > half; n++ {
		r.runLength -= r.bitLength
		b := r.state
		r.bits = r.bits<<1 | b
		if bits.OnesCount32((r.bits&accessCodeMask)^accessCode) <= accessCodeErrs {
			b |= bitPreamble
		}
		r.dec.feed(b, rssi)
	}
	// PI controller on the bit length (Kp 1/32, Ki 1/16), as in rtl-wmbus.
	r.cumErr += r.runLength
	r.bitLength += (r.runLength + r.cumErr/16) / (32 * n)
	r.state, r.runLength = state, 1
}

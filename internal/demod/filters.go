// Copyright (c) 2021 <xael.south@yandex.com> (rtl-wmbus, BSD-2-Clause)
// Go port: Copyright 2026 Gunnar Inge. See NOTICE.

package demod

// firf is a float32 FIR filter: y[n] = sum b[k]*x[n-k] (rtl-wmbus fir.h).
type firf struct {
	b    []float32
	hist []float32
	i    int
}

func newFIR(b []float32) *firf { return &firf{b: b, hist: make([]float32, len(b))} }

func (f *firf) step(x float32) float32 {
	n := len(f.b)
	f.hist[f.i] = x
	var y float32
	j := f.i
	for k := 0; k < n; k++ {
		y += f.b[k] * f.hist[j]
		j--
		if j < 0 {
			j = n - 1
		}
	}
	f.i++
	if f.i >= n {
		f.i = 0
	}
	return y
}

// iirf is a cascade of biquad sections (rtl-wmbus iir.h).
type iirf struct {
	b, a []float32 // 3 per section, a[0] assumed 1
	gain float32
	hist []float32
}

func newIIR(gain float32, b, a []float32) *iirf {
	return &iirf{b: b, a: a, gain: gain, hist: make([]float32, len(b))}
}

func (f *iirf) step(x float32) float32 {
	for s := 0; s < len(f.b)/3; s++ {
		a, b, h := f.a[3*s:], f.b[3*s:], f.hist[3*s:]
		h[0] = x - (a[1]*h[1] + a[2]*h[2])
		x = b[0]*h[0] + b[1]*h[1] + b[2]*h[2]
		h[2] = h[1]
		h[1] = h[0]
	}
	return x * f.gain
}

// mavgi is an integer moving average (rtl-wmbus moving_average_filter.h).
// The C code takes an int, so the float input is truncated toward zero.
type mavgi struct {
	hist []int32
	i    int
	sum  int32
}

func newMAVG(n int) *mavgi { return &mavgi{hist: make([]int32, n)} }

func (f *mavgi) step(x float32) float32 {
	s := int32(x)
	f.sum = f.sum - f.hist[f.i] + s
	f.hist[f.i] = s
	f.i++
	if f.i >= len(f.hist) {
		f.i = 0
	}
	return float32(f.sum) / float32(len(f.hist))
}

// Coefficients from rtl-wmbus rtl_wmbus.c.
var (
	// lp_fir_butter_800kHz_100kHz_160kHz: post-discriminator low pass.
	lpPostDemod = []float32{-0.00456638213, -0.002571450348, 0.02689425925, 0.1141330398, 0.2264456422, 0.2793297826, 0.2264456422, 0.1141330398, 0.02689425925, -0.002571450348, -0.00456638213}

	// bp_iir_cheb1_800kHz_90kHz_98kHz_102kHz_110kHz: clock recovery band pass at the 100 kchip/s rate.
	bpClockGain = float32(1.874981046e-06)
	bpClockB    = []float32{1, 1.999994649, 0.9999946492, 1, -1.99999482, 0.9999948196, 1, 1.703868036e-07, -1.000010531}
	bpClockA    = []float32{1, -1.387139203, 0.9921518712, 1, -1.403492665, 0.9845934971, 1, -1.430055639, 0.9923856172}
)

// deglitch counts ones among the last bits; index is the last 6 raw bits
// (the C code masks with 0x3F into a 128-entry table).
var deglitch = [128]uint8{
	0, 0, 0, 0, 0, 0, 0, 1,
	0, 0, 0, 1, 0, 1, 1, 1,
	0, 0, 0, 1, 0, 1, 1, 1,
	0, 1, 1, 1, 1, 1, 1, 1,
	0, 0, 0, 1, 0, 1, 1, 1,
	0, 1, 1, 1, 1, 1, 1, 1,
	0, 1, 1, 1, 1, 1, 1, 1,
	1, 1, 1, 1, 1, 1, 1, 1,
	0, 0, 0, 1, 0, 1, 1, 1,
	0, 1, 1, 1, 1, 1, 1, 1,
	0, 1, 1, 1, 1, 1, 1, 1,
	1, 1, 1, 1, 1, 1, 1, 1,
	0, 1, 1, 1, 1, 1, 1, 1,
	1, 1, 1, 1, 1, 1, 1, 1,
	1, 1, 1, 1, 1, 1, 1, 1,
	1, 1, 1, 1, 1, 1, 1, 1,
}

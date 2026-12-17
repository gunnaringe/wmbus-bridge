package burst

import (
	"encoding/hex"
	"math/rand/v2"
	"os"
	"slices"
	"testing"

	"github.com/gunnaringe/wmbus-bridge/internal/demod"
)

func frames(t *testing.T, feed func(w func([]byte))) []string {
	t.Helper()
	var out []string
	dm := demod.New(func(f demod.Frame) {
		if f.CRCOK {
			out = append(out, f.Mode+" "+hex.EncodeToString(f.Data))
		}
	})
	feed(func(p []byte) { dm.Write(p) })
	slices.Sort(out)
	return slices.Compact(out)
}

// Demodulating only the bursts must find the same frames as demodulating
// everything, on the public rtl-wmbus sample (two T1 meters).
func TestBurstsKeepEveryFrame(t *testing.T) {
	iq, err := os.ReadFile("../demod/testdata/rtl-wmbus-samples2.cu8")
	if err != nil {
		t.Fatal(err)
	}
	full := frames(t, func(w func([]byte)) { w(iq) })
	if len(full) == 0 {
		t.Fatal("no frames in the sample")
	}
	kept := 0
	nb := 0
	got := frames(t, func(w func([]byte)) {
		d := New(Config{}, func(b []byte) {
			nb++
			kept += len(b)
			w(b)
			w(Gap)
		})
		for p := iq; len(p) > 0; p = p[min(len(p), 4093):] {
			d.Write(p[:min(len(p), 4093)])
		}
	})
	if !slices.Equal(got, full) {
		t.Errorf("frames from bursts:\n%v\nfrom the full stream:\n%v", got, full)
	}
	t.Logf("%d bursts, %d of %d bytes kept (%.1f%%), %d frames", nb, kept, len(iq), 100*float64(kept)/float64(len(iq)), len(full))
}

func noise(r *rand.Rand, n int, std float64) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(max(0, min(255, 127.5+r.NormFloat64()*std)))
	}
	return b
}

func TestNoiseAloneSendsNothing(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	bursts := 0
	d := New(Config{}, func([]byte) { bursts++ })
	d.Write(noise(r, 3_200_000, 22)) // one second of the live stick's noise
	if bursts != 0 {
		t.Errorf("%d bursts from pure noise", bursts)
	}
	st := d.Stats()
	if st.Level < 20 || st.Level > 24 {
		t.Errorf("level = %.1f, want about 22", st.Level)
	}
	if st.Samples != 1_600_000 {
		t.Errorf("samples = %d", st.Samples)
	}
}

func TestBurstHasMargins(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var got [][]byte
	d := New(Config{}, func(b []byte) { got = append(got, slices.Clone(b)) })
	d.Write(noise(r, 200*BlockBytes, 10))
	d.Write(noise(r, 20*BlockBytes, 40)) // a 3 ms "telegram"
	d.Write(noise(r, 200*BlockBytes, 10))
	if len(got) != 1 {
		t.Fatalf("%d bursts, want 1", len(got))
	}
	if want := (32 + 20 + 32) * BlockBytes; len(got[0]) != want {
		t.Errorf("burst is %d bytes, want %d (pre + signal + hang)", len(got[0]), want)
	}
}

func TestEndlessSignalBecomesFloor(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	n := 0
	d := New(Config{MaxBlocks: 100}, func([]byte) { n++ })
	d.Write(noise(r, 100*BlockBytes, 10))
	d.Write(noise(r, 2000*BlockBytes, 40)) // the noise floor jumps and stays
	if n != 1 {
		t.Errorf("%d bursts, want 1 capped burst and then quiet", n)
	}
}

func TestFlatStick(t *testing.T) {
	d := New(Config{}, func([]byte) {})
	flat := make([]byte, 320_000)
	for i := range flat {
		flat[i] = 127 + byte(i%5/4)
	}
	d.Write(flat)
	if st := d.Stats(); st.Level > 1 {
		t.Errorf("dead stick level = %.2f, want < 1", st.Level)
	}
}

func BenchmarkDetector(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	buf := noise(r, 1<<20, 22)
	d := New(Config{}, func([]byte) {})
	b.SetBytes(int64(len(buf)))
	for b.Loop() {
		d.Write(buf)
	}
}

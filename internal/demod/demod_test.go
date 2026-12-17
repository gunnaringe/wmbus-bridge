package demod

import (
	"bufio"
	"encoding/hex"
	"os"
	"slices"
	"strings"
	"testing"
)

// testdata/rtl-wmbus-samples2.cu8 is samples/samples2.bin from rtl-wmbus
// (public, two T1 meters); the golden file is what the C rtl_wmbus prints for it.
func golden(t *testing.T) (ok, all []string) {
	f, err := os.Open("testdata/rtl-wmbus-samples2.golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		p := strings.Split(s.Text(), ";")
		h := strings.TrimPrefix(p[len(p)-1], "0x")
		all = append(all, p[0]+" "+h)
		if p[1] == "1" {
			ok = append(ok, p[0]+" "+h)
		}
	}
	return
}

func run(t testing.TB, d func(*Demodulator)) (ok, all []string) {
	iq, err := os.ReadFile("testdata/rtl-wmbus-samples2.cu8")
	if err != nil {
		t.Fatal(err)
	}
	var dm *Demodulator
	dm = New(func(f Frame) {
		s := f.Mode + " " + hex.EncodeToString(f.Data)
		all = append(all, s)
		if f.CRCOK {
			ok = append(ok, s)
		}
	})
	if d != nil {
		d(dm)
	}
	// odd chunk sizes to exercise the I/Q split across writes
	for len(iq) > 0 {
		n := min(len(iq), 4093)
		dm.Write(iq[:n])
		iq = iq[n:]
	}
	return
}

func TestGolden(t *testing.T) {
	wantOK, wantAll := golden(t)
	gotOK, gotAll := run(t, nil)
	for _, g := range gotAll {
		t.Log("got ", g[:min(len(g), 60)])
	}
	for _, w := range wantAll {
		t.Log("want", w[:min(len(w), 60)])
	}
	slices.Sort(wantOK)
	slices.Sort(gotOK)
	if !slices.Equal(wantOK, gotOK) {
		t.Fatalf("CRC-valid frames differ:\n got %v\nwant %v", gotOK, wantOK)
	}
}

func BenchmarkDemod(b *testing.B) {
	iq, err := os.ReadFile("testdata/rtl-wmbus-samples2.cu8")
	if err != nil {
		b.Fatal(err)
	}
	dm := New(func(Frame) {})
	b.SetBytes(int64(len(iq)))
	b.ResetTimer()
	for range b.N {
		dm.Write(iq)
	}
	b.ReportMetric(float64(len(iq)/2*b.N)/b.Elapsed().Seconds()/1e6, "Msps")
}

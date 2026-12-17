package demod

import (
	"math"
	"testing"
)

func TestAtan2pi(t *testing.T) {
	var worst float64
	for a := -math.Pi; a < math.Pi; a += 0.0007 {
		for _, r := range []float64{0.01, 1, 200} {
			y, x := r*math.Sin(a), r*math.Cos(a)
			got := float64(atan2pi(float32(y), float32(x)))
			want := math.Atan2(y, x) / math.Pi
			if d := math.Abs(got - want); d > worst && math.Abs(math.Abs(want)-1) > 1e-6 {
				worst = d
			}
		}
	}
	if worst > 2e-5 {
		t.Fatalf("worst error %g", worst)
	}
	t.Logf("worst error %g (of pi)", worst)
}

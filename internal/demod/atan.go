package demod

// atan2pi returns atan2(y, x)/pi in float32 with an 11th-order odd polynomial
// (max error about 1e-5 rad), much cheaper than math.Atan2 on small ARM cores.
func atan2pi(y, x float32) float32 {
	if x == 0 && y == 0 {
		return 0
	}
	ax, ay := x, y
	if ax < 0 {
		ax = -ax
	}
	if ay < 0 {
		ay = -ay
	}
	swap := ay > ax
	var z float32
	if swap {
		z = ax / ay
	} else {
		z = ay / ax
	}
	z2 := z * z
	// minimax atan(z) for z in [0,1], max error about 1e-5 rad, then /pi
	a := z * (0.99997726 + z2*(-0.33262347+z2*(0.19354346+z2*(-0.11643287+z2*(0.05265332+z2*-0.01172120))))) * (1 / 3.14159265)
	if swap {
		a = 0.5 - a
	}
	if x < 0 {
		a = 1 - a
	}
	if y < 0 {
		a = -a
	}
	return a
}

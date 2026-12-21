package nn

import (
	"math"
	"testing"
)

func TestExp(t *testing.T) {
	for x := float32(0); x > -90; x -= 0.0137 {
		want := math.Exp(float64(x))
		if x <= -87 {
			want = 0
		}
		if got := float64(exp(x)); math.Abs(got-want) > 2e-7*want {
			t.Fatalf("exp(%v) = %v, want %v", x, got, want)
		}
	}
	if got := exp(float32(math.NaN())); got == got {
		t.Errorf("exp(NaN) = %v", got)
	}
}

func TestActivations(t *testing.T) {
	for x := float32(-10); x < 10; x += 0.00137 {
		f := float64(x)
		for name, c := range map[string]struct {
			t    *Activation
			want float64
		}{
			"gelu":      {GELU, f * 0.5 * math.Erfc(-f/math.Sqrt2)},
			"gelu tanh": {GELUTanh, 0.5 * f * (1 + math.Tanh(math.Sqrt(2/math.Pi)*(f+0.044715*f*f*f)))},
		} {
			got := []float32{x}
			c.t.Apply(got)
			if math.Abs(float64(got[0])-c.want) > 1e-6 {
				t.Fatalf("%s(%v) = %v, want %v", name, x, got[0], c.want)
			}
		}
	}
}

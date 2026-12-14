package rocfft

import (
	"math"
	"math/cmplx"
	"testing"
)

func TestStageTwiddles(t *testing.T) {
	// Radix lengths 2,4,8. Each stage omits j=0.
	x := twiddles([]int{2, 2, 2})
	for i, want := range []complex128{1, -1i, 1, complex(math.Sqrt(.5), -math.Sqrt(.5)), -1i, complex(-math.Sqrt(.5), -math.Sqrt(.5))} {
		if v := readValue(x[8*i:]); !(cmplx.Abs(v-want) < 1e-6) {
			t.Fatalf("twiddle %d: %g want %g", i, v, want)
		}
	}
}

func TestForward(t *testing.T) {
	for _, p := range []Parameters{{16, 1, 8}, {4, 2, 1}, {2, 3, 1}} {
		out := make([]byte, 0, p.resultBytes())
		// Evaluate the complete multidimensional phase independently.
		for b := range p.BatchCount {
			for k := range p.points() {
				var y complex128
				for i := range p.points() {
					phase := 0
					for d := 1; d < p.points(); d *= p.Size {
						phase += (k / d % p.Size) * (i / d % p.Size)
					}
					y += input(b*p.points()+i) * cmplx.Rect(1, -2*math.Pi*float64(phase)/float64(p.Size))
				}
				out = appendValue(out, y)
			}
		}
		if err := p.verify(out); err != nil {
			t.Fatal(err)
		}
		out[len(out)-1] = 0x7f
		if err := p.verify(out); err == nil {
			t.Fatal("corruption in final imaginary component was accepted")
		}
	}
}

// Package rocfft runs original MI300X complex forward transforms.
package rocfft

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/cmplx"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

type Parameters struct {
	Size       int `json:"size"`
	Rank       int `json:"rank"`
	BatchCount int `json:"batch_count"`
}

func (p Parameters) points() int {
	n := 1
	for range p.Rank {
		n *= p.Size
	}
	return n
}

func (p Parameters) resultBytes() int { return 8 * p.points() * p.BatchCount }

func input(i int) complex128 {
	return complex(float64(librarydata.Value(i, 1)), float64(librarydata.Value(i, 2)))
}

func appendValue(dst []byte, v complex128) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, math.Float32bits(float32(real(v))))
	return binary.LittleEndian.AppendUint32(dst, math.Float32bits(float32(imag(v))))
}

func readValue(src []byte) complex128 {
	return complex(librarydata.OutputValue(src, "fp32"), librarydata.OutputValue(src[4:], "fp32"))
}

func (p Parameters) inputBytes() []byte {
	data := make([]byte, 0, p.resultBytes())
	for i := range p.points() * p.BatchCount {
		data = appendValue(data, input(i))
	}
	return data
}

// Build each Stockham stage in rocFFT order. The first radix uses no
// twiddles. For subsequent radices, skip the trivial j=0 factor.
func twiddles(radices []int) []byte {
	var data []byte
	span := radices[0]
	for _, radix := range radices[1:] {
		next := span * radix
		for k := range span {
			theta := -2 * math.Pi * float64(k) / float64(next)
			for j := 1; j < radix; j++ {
				data = appendValue(data, cmplx.Rect(1, float64(j)*theta))
			}
		}
		span = next
	}
	return data
}

// Compute a separable direct DFT in double precision. This is independent
// of the FFT factorization and checks every bin in every batch.
func (p Parameters) reference() []complex128 {
	n := p.Size
	roots := make([]complex128, n)
	for k := range n {
		roots[k] = cmplx.Rect(1, -2*math.Pi*float64(k)/float64(n))
	}
	src := make([]complex128, p.points()*p.BatchCount)
	dst := make([]complex128, len(src))
	for i := range src {
		src[i] = input(i)
	}
	for stride := 1; stride < p.points(); stride *= n {
		for base := 0; base < len(src); base += stride * n {
			for offset := range stride {
				for k := range n {
					var sum complex128
					for j := range n {
						sum += src[base+offset+j*stride] * roots[j*k%n]
					}
					dst[base+offset+k*stride] = sum
				}
			}
		}
		src, dst = dst, src
	}
	return src
}

func (p Parameters) verify(data []byte) error {
	if len(data) != p.resultBytes() {
		return fmt.Errorf("rocFFT output size mismatch: %d", len(data))
	}
	scale := math.Sqrt(float64(p.points()))
	for i, want := range p.reference() {
		got := readValue(data[i*8:])
		if !(cmplx.Abs(got-want) <= 5e-5*(1+scale+cmplx.Abs(want))) {
			return fmt.Errorf("rocFFT mismatch at output[%d]: got %g want %g", i, got, want)
		}
	}
	return nil
}

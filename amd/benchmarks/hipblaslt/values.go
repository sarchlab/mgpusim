package hipblaslt

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/bitops"
)

// The hardware host hashes the physical (stored) index across all batches.
// Every input is an exact multiple of 1/16 in [-0.5, 0.5] in every format.
func value(i int, seed uint32) float32 {
	x := uint32(i) + seed
	x = (x ^ (x >> 16)) * 0x7feb352d
	x = (x ^ (x >> 15)) * 0x846ca68b
	x ^= x >> 16
	return float32(int(x%17)-8) / 16
}

func input(dtype string, elements int, seed uint32) []byte {
	// A tiny table avoids repeating the conversion on large matrices.
	var table [17][4]byte
	for i := range table {
		f := float32(i-8) / 16
		bits := math.Float32bits(f)
		switch dtype {
		case "fp32":
			binary.LittleEndian.PutUint32(table[i][:], bits)
		case "bf16":
			binary.LittleEndian.PutUint16(table[i][:], uint16(bits>>16))
		case "fp16":
			binary.LittleEndian.PutUint16(table[i][:], bitops.Float64ToFloat16(float64(f)))
		case "fp8":
			// gfx942 E4M3 FNUZ has exponent bias 8 and one zero.
			if f != 0 {
				table[i][0] = byte(bits>>24&0x80 | ((bits>>23)-119)&15<<3 | bits>>20&7)
			}
		}
	}
	width := byteWidth(dtype)
	out := make([]byte, elements*width)
	for i := range elements {
		idx := int(value(i, seed)*16) + 8
		copy(out[i*width:], table[idx][:width])
	}
	return out
}

func outputValue(data []byte, dtype string) float64 {
	switch dtype {
	case "fp32":
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(data)))
	case "bf16":
		return float64(math.Float32frombits(uint32(binary.LittleEndian.Uint16(data)) << 16))
	}
	h := binary.LittleEndian.Uint16(data)
	sign := 1.
	if h&0x8000 != 0 {
		sign = -1
	}
	exp := int(h >> 10 & 31)
	frac := float64(h & 1023)
	switch exp {
	case 0:
		return sign * math.Ldexp(frac, -24)
	case 31:
		return math.NaN() // reject infinities and NaNs
	default:
		return sign * math.Ldexp(1024+frac, exp-25)
	}
}

func (p Parameters) reference(batch, row, col int) float64 {
	m, n, k := p.dimensions()
	var sum float64
	for j := range k {
		a, b := row*k+j, j*n+col
		if p.Transpose[0] == 'T' {
			a = j*m + row
		}
		if p.Transpose[1] == 'T' {
			b = col*k + j
		}
		sum += float64(value(batch*m*k+a, 1) * value(batch*n*k+b, 2))
	}
	if p.Epilogue != "none" {
		sum += float64(value(col, 3))
	}
	if p.Epilogue == "bias_gelu" {
		sum *= 0.5 * (1 + math.Tanh(math.Sqrt(2/math.Pi)*(sum+0.044715*sum*sum*sum)))
	}
	return sum
}

// Bound CPU reference cost on large cases, while checking every value
// of small outputs. Keep the same reference and tolerances for both.
func verificationIndices(n int, full bool) []int {
	if !full {
		return []int{0, n / 2, n - 1}
	}
	a := make([]int, n)
	for i := range a {
		a[i] = i
	}
	return a
}

func (p Parameters) verify(data []byte) error {
	m, n, _ := p.dimensions()
	dtype := p.outputType()
	width := byteWidth(dtype)
	if len(data) != p.BatchCount*m*n*width {
		return fmt.Errorf("invalid hipBLASLt output size %d", len(data))
	}
	full := p.BatchCount*m*n <= 4096
	rows, cols := verificationIndices(m, full), verificationIndices(n, full)
	for b := range p.BatchCount {
		for _, r := range rows {
			for _, c := range cols {
				got := outputValue(data[((b*m+r)*n+c)*width:], dtype)
				want := p.reference(b, r, c)
				tol := 1e-5
				if dtype == "fp16" {
					tol = .002 * (1 + math.Abs(want))
				}
				if dtype == "bf16" {
					tol = .01 * (1 + math.Abs(want))
				}
				if !(math.Abs(got-want) <= tol) {
					return fmt.Errorf("verification failed at D[%d,%d,%d]: expected %g, got %g", b, r, c, want, got)
				}
			}
		}
	}
	return nil
}

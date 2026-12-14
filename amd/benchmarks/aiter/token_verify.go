package aiter

import (
	"encoding/binary"
	"fmt"
	"math"
)

func (p Parameters) verifyToken(out, aux []byte) error {
	primary, secondary := p.outputSizes()
	if len(out) != primary || len(aux) != secondary {
		return fmt.Errorf("token output size mismatch")
	}
	if p.Operation == TopK {
		return p.verifyTopK(out, aux)
	}
	return p.verifyQuant(out, aux)
}

func (p Parameters) verifyQuant(data, scales []byte) error {
	limit := 127
	if p.DType == "fp8" {
		limit = 240
	}
	var reference [35]byte
	for i := range reference {
		if p.DType == "int8" {
			reference[i] = byte((i - 17) * limit / 17)
		} else {
			reference[i] = fp8Level(i - 17)
		}
	}
	for r := range p.Rows {
		want := float64(int(17)<<uint(r%4)) / 16 / float64(limit)
		got := float64(math.Float32frombits(binary.LittleEndian.Uint32(scales[r*4:])))
		if !(math.Abs(want-got) <= 1e-6*want) {
			return fmt.Errorf("scale[%d] mismatch: got %g want %g", r, got, want)
		}
		for c := range p.Width {
			expected := reference[(c*13+r*7)%35]
			if v := data[r*p.Width+c]; v != expected {
				return fmt.Errorf("quant[%d,%d] mismatch: got %#x want %#x", r, c, v, expected)
			}
		}
	}
	return nil
}

// Each nonzero input level lies in the normal E4M3 FNUZ range after
// scaling. Choose its closest value independently of GPU instructions.
func fp8Level(level int) byte {
	if level == 0 {
		return 0
	}
	sign := byte(0)
	if level < 0 {
		sign = 128
		level = -level
	}
	v := float64(level*240) / 17
	mantissa, exp := math.Frexp(v)
	return sign | byte((exp+7)*8+int(math.RoundToEven(mantissa*16))-8)
}

func (p Parameters) verifyTopK(weights, ids []byte) error {
	for r := range p.Rows {
		// The multiplier is odd and the expert count is a power of two,
		// so the logits are a permutation with unique maxima.
		var best [2]int
		for e := range p.Experts {
			rank := p.Experts - 1 - (e*13+r*7)%p.Experts
			if rank <= 1 {
				best[rank] = e
			}
		}
		first := 1 / (1 + math.Exp(-float64(1+r%3)/16))
		for j, expectedID := range best {
			offset := (2*r + j) * 4
			id := binary.LittleEndian.Uint32(ids[offset:])
			got := float64(math.Float32frombits(binary.LittleEndian.Uint32(weights[offset:])))
			want := first
			if j == 1 {
				want = 1 - first
			}
			if int(id) != expectedID || !(math.Abs(got-want) <= 1e-5) {
				return fmt.Errorf("router[%d,%d] mismatch: got (%d,%g) want (%d,%g)", r, j, id, got, expectedID, want)
			}
		}
	}
	return nil
}

package aiter

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

func frequency(r, j int) (float32, float32) {
	angle := float64(r) * math.Pow(10000, -float64(j)/64)
	return float32(math.Cos(angle)), float32(math.Sin(angle))
}

func rotaryTables(rows int) (cos, sin, positions []byte) {
	cos, sin, positions = make([]byte, rows*64*4), make([]byte, rows*64*4), make([]byte, rows*4)
	for r := range rows {
		binary.LittleEndian.PutUint32(positions[4*r:], uint32(r))
		for j := range 64 {
			c, s := frequency(r, j)
			offset := 4 * (64*r + j)
			binary.LittleEndian.PutUint32(cos[offset:], math.Float32bits(c))
			binary.LittleEndian.PutUint32(sin[offset:], math.Float32bits(s))
		}
	}
	return cos, sin, positions
}

func value(i int) float32 { return 4 * librarydata.Value(i, 1) }

func (p Parameters) expected(row, col int) float32 {
	if p.Operation == SiLU {
		base := row*2*p.Width + col
		gate := value(base)
		return gate / (1 + float32(math.Exp(float64(-gate)))) * value(base+p.Width)
	}
	i := row*p.columns() + col
	c, s := frequency(row, col%64)
	if col%128 < 64 {
		return value(i)*c - value(i+64)*s
	}
	return value(i)*c + value(i-64)*s
}

func (p Parameters) verify(out []byte) error {
	if p.attention() {
		return p.verifyAttention(out)
	}
	columns := p.columns()
	if len(out) != 2*p.Rows*columns {
		return fmt.Errorf("AITER result length mismatch")
	}
	tol := .002
	if p.DType == "bf16" {
		tol = .01
	}
	for row := range p.Rows {
		if p.Rows*columns > 4096 && row != 0 && row != p.Rows/2 && row != p.Rows-1 {
			continue
		}
		for col := range columns {
			got := librarydata.OutputValue(out[2*(row*columns+col):], p.DType)
			want := float64(p.expected(row, col))
			if !(math.Abs(got-want) <= tol*(1+math.Abs(want))) {
				return fmt.Errorf("output[%d,%d] mismatch: got %g, want %g", row, col, got, want)
			}
		}
	}
	return nil
}

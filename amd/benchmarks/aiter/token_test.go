package aiter

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

func TestTokenGeometry(t *testing.T) {
	for _, tc := range []struct {
		p               Parameters
		blocks, threads int
	}{
		{Parameters{Operation: Quant, Rows: 128, Width: 1024, DType: "fp8"}, 128, 256},
		{Parameters{Operation: Quant, Rows: 256, Width: 1024, DType: "int8"}, 64, 256},
		{Parameters{Operation: Quant, Rows: 2048, Width: 4096, DType: "int8"}, 2048, 256},
		{Parameters{Operation: Quant, Rows: 2048, Width: 8192, DType: "fp8"}, 2048, 256},
		{Parameters{Operation: TopK, Rows: 512, Experts: 8, DType: "bf16"}, 512, 64},
		{Parameters{Operation: TopK, Rows: 1024, Experts: 8, DType: "bf16"}, 128, 64},
		{Parameters{Operation: TopK, Rows: 512, Experts: 64, DType: "bf16"}, 512, 64},
		{Parameters{Operation: TopK, Rows: 1024, Experts: 64, DType: "bf16"}, 64, 64},
	} {
		p := tc.p
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		grid, group := p.geometry()
		if grid != [3]uint32{uint32(tc.blocks * tc.threads), 1, 1} || group != [3]uint16{uint16(tc.threads), 1, 1} {
			t.Fatalf("shape %+v got %v/%v", p, grid, group)
		}
		args := p.packArgs(1, 2, 3, benchmarks.NewGFX942LaunchDimensions(grid, group), uint64(p.tokenArgSize()))
		if p.Operation == Quant {
			if len(args) != p.tokenArgSize() {
				t.Fatal(len(args))
			}
		} else if got := binary.LittleEndian.Uint32(args[p.tokenArgSize():]); got != uint32(tc.blocks) {
			t.Fatal(got)
		}
		if path := os.Getenv("AITER_" + strings.ToUpper(p.Operation) + "_HSACO"); path != "" {
			if _, err := p.code(path); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRoutingSelection(t *testing.T) {
	p := Parameters{Operation: TopK, Rows: 4, Experts: 8, DType: "bf16"}
	data := p.tokenInput()
	weights, ids := make([]byte, 32), make([]byte, 32)
	for row := range 4 {
		rank := [2]int{-1, -1}
		score := func(e int) float64 {
			if e < 0 {
				return math.Inf(-1)
			}
			return librarydata.OutputValue(data[(row*8+e)*2:], "bf16")
		}
		for e := range 8 {
			if score(e) > score(rank[0]) {
				rank = [2]int{e, rank[0]}
			} else if score(e) > score(rank[1]) {
				rank[1] = e
			}
		}
		sum := math.Exp(score(rank[0])) + math.Exp(score(rank[1]))
		for k, e := range rank {
			offset := 4 * (2*row + k)
			binary.LittleEndian.PutUint32(ids[offset:], uint32(e))
			binary.LittleEndian.PutUint32(weights[offset:], math.Float32bits(float32(math.Exp(score(e))/sum)))
		}
	}
	if err := p.verifyToken(weights, ids); err != nil {
		t.Fatal(err)
	}
	ids[28] ^= 1
	if p.verifyToken(weights, ids) == nil {
		t.Fatal("accepted wrong final expert")
	}
	ids[28] ^= 1
	binary.LittleEndian.PutUint32(weights[28:], math.Float32bits(float32(math.NaN())))
	if p.verifyToken(weights, ids) == nil {
		t.Fatal("accepted nonfinite probability")
	}
}

func TestQuantLevels(t *testing.T) {
	for _, dtype := range []string{"fp8", "int8"} {
		p := Parameters{Operation: Quant, Rows: 4, Width: 1024, DType: dtype}
		data := p.tokenInput()
		out, scales := make([]byte, 4096), make([]byte, 16)
		limit := 127.
		if dtype == "fp8" {
			limit = 240
		}
		for row := range p.Rows {
			peak := math.Ldexp(17./16, row)
			scale := peak / limit
			binary.LittleEndian.PutUint32(scales[4*row:], math.Float32bits(float32(scale)))
			for i := row * p.Width; i < (row+1)*p.Width; i++ {
				x := librarydata.OutputValue(data[2*i:], "bf16") * limit / peak
				if dtype == "fp8" {
					out[i] = nearestByte(x)
				} else {
					out[i] = byte(int(x))
				}
			}
		}
		if err := p.verifyToken(out, scales); err != nil {
			t.Fatal(err)
		}
		out[len(out)-1] ^= 1
		if p.verifyToken(out, scales) == nil {
			t.Fatal("accepted wrong final byte")
		}
		out[len(out)-1] ^= 1
		scales[15] ^= 1
		if p.verifyToken(out, scales) == nil {
			t.Fatal("accepted wrong final scale")
		}
	}
}

func nearestByte(x float64) byte {
	best, delta := byte(0), math.Abs(x)
	for code := 8; code <= 127; code++ {
		v := math.Ldexp(1+float64(code&7)/8, code/8-8)
		if d := math.Abs(v - math.Abs(x)); d < delta {
			best, delta = byte(code), d
		}
	}
	if x < 0 {
		return best | 128
	}
	return best
}

package aiter

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	"github.com/sarchlab/mgpusim/v5/amd/bitops"
)

func TestGeometry(t *testing.T) {
	for _, tc := range []struct {
		p           Parameters
		grid, group int
	}{
		{Parameters{Operation: RoPE, Rows: 1, DType: "bf16", Heads: 8}, 256, 256},
		{Parameters{Operation: RoPE, Rows: 4, DType: "fp16", Heads: 32}, 256, 256},
		{Parameters{Operation: RoPE, Rows: 257, DType: "fp16", Heads: 8}, 65 * 256, 256},
		{Parameters{Operation: RoPE, Rows: 2048, DType: "bf16", Heads: 32}, 512 * 256, 256},
		{Parameters{Operation: SiLU, Rows: 9, DType: "fp16", Width: 4096}, 9 * 512, 512},
		{Parameters{Operation: SiLU, Rows: 2048, DType: "bf16", Width: 11008}, 2048 * 512, 512},
	} {
		if err := tc.p.Validate(); err != nil {
			t.Fatal(err)
		}
		grid, group := tc.p.geometry()
		if grid != [3]uint32{uint32(tc.grid), 1, 1} || group != [3]uint16{uint16(tc.group), 1, 1} {
			t.Fatalf("geometry %+v: %v/%v", tc.p, grid, group)
		}
	}
	for _, p := range []Parameters{
		{Operation: RoPE, Rows: 0, DType: "bf16", Heads: 8},
		{Operation: RoPE, Rows: 10, DType: "fp16", Heads: 8},
		{Operation: RoPE, Rows: 1, DType: "fp16", Heads: 16},
		{Operation: SiLU, Rows: 16, DType: "fp32", Width: 4096},
		{Operation: SiLU, Rows: 1, DType: "fp16", Width: 8192},
		{Operation: SiLU, Rows: 1, DType: "bf16", Heads: 32, Width: 11008},
	} {
		if p.Validate() == nil {
			t.Fatalf("accepted %+v", p)
		}
	}
}

func TestRotaryTables(t *testing.T) {
	c, s, pos := rotaryTables(3)
	u32 := binary.LittleEndian.Uint32
	if u32(pos[8:]) != 2 || u32(c) != math.Float32bits(1) || u32(s) != 0 ||
		u32(c[256:]) != math.Float32bits(float32(math.Cos(1))) ||
		u32(s[(2*64+16)*4:]) != math.Float32bits(float32(math.Sin(.2))) {
		t.Fatal("wrong frequency tables or positions")
	}
}

func TestVerification(t *testing.T) {
	for _, dtype := range []string{"fp16", "bf16"} {
		for _, p := range []Parameters{
			{Operation: RoPE, Rows: 3, DType: dtype, Heads: 8},
			{Operation: SiLU, Rows: 3, DType: dtype, Width: 4096},
		} {
			checkOutput(t, p)
		}
	}
}

func checkOutput(t *testing.T, p Parameters) {
	t.Helper()
	n := p.Rows * p.columns()
	in := librarydata.ScaledInput(p.DType, 2*n, 1, 4, 0)
	read := func(i int) float64 { return librarydata.OutputValue(in[2*i:], p.DType) }
	out := make([]byte, 2*n)
	for i := range n {
		row, col := i/p.columns(), i%p.columns()
		var y float64
		if p.Operation == RoPE {
			a := float64(row) / math.Pow(10000, float64(col%64)/64)
			x := read(i ^ 64)
			if col%128 < 64 {
				x = -x
			}
			y = read(i)*math.Cos(a) + x*math.Sin(a)
		} else {
			gate := read(row*2*p.Width + col)
			y = gate * read(row*2*p.Width+p.Width+col) / (1 + math.Exp(-gate))
		}
		bits := bitops.Float64ToFloat16(y)
		if p.DType == "bf16" {
			bits = uint16(math.Float32bits(float32(y)) >> 16)
		}
		binary.LittleEndian.PutUint16(out[2*i:], bits)
	}
	if err := p.verify(out); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint16(out[2*n-2:], 0x7fff)
	if err := p.verify(out); err == nil || !strings.Contains(err.Error(), " mismatch:") {
		t.Fatalf("expected verification mismatch, got %v", err)
	}
}

func TestPinnedObjects(t *testing.T) {
	for _, op := range []string{RoPE, SiLU} {
		t.Run(op, func(t *testing.T) {
			env := "AITER_" + strings.ToUpper(op) + "_HSACO"
			path := os.Getenv(env)
			if path == "" {
				t.Skip("set " + env + " to test the measured image")
			}
			for _, dtype := range []string{"fp16", "bf16"} {
				if _, err := (Parameters{Operation: op, DType: dtype}).code(path); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

package rmsnorm

import (
	"encoding/binary"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	"github.com/sarchlab/mgpusim/v5/amd/bitops"
)

func TestLaunchDimensions(t *testing.T) {
	for _, c := range []struct {
		rows, hidden, width, threads, packed, blocks int
	}{
		{1, 1024, 8, 64, 1, 1},
		{17, 1024, 8, 64, 16, 2},
		{255, 4096, 8, 256, 4, 64},
		{256, 4096, 8, 256, 1, 256},
		{257, 4095, 1, 256, 1, 257},
		{4096, 8192, 8, 256, 1, 4096},
	} {
		p := Parameters{c.rows, c.hidden, "bf16", "plain"}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		grid, group := p.geometry()
		if group != [3]uint16{uint16(c.threads), uint16(c.packed), 1} ||
			grid != [3]uint32{uint32(c.threads * c.blocks), uint32(c.packed), 1} || p.vectorWidth() != c.width {
			t.Fatalf("wrong launch for %+v: %v %v", c, grid, group)
		}
	}
	for _, p := range []Parameters{
		{0, 4096, "fp16", "plain"}, {10, 4096, "fp16", "plain"}, {1, 4094, "fp16", "plain"},
		{1, 4096, "fp32", "plain"}, {1, 4096, "fp16", "fuse"},
	} {
		if p.Validate() == nil {
			t.Fatalf("unexpected support %+v", p)
		}
	}
}

func TestKernelABI(t *testing.T) {
	p := Parameters{255, 4096, "fp16", "add"}
	grid, group := p.geometry()
	args := kernelArgs{
		Out: 1, In: 2, Weight: 3, Residual: 4, ResidualOut: 5, Epsilon: epsilon,
		Rows: 255, Hidden: 4096, Stride: 4096, Launch: benchmarks.NewGFX942LaunchDimensions(grid, group),
	}
	data, err := binary.Append(nil, binary.LittleEndian, args)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []uint32{
		1, 0, 2, 0, 3, 0, 4, 0, 5, 0, math.Float32bits(epsilon), 255, 4096, 4096,
		0, 0, 64, 1, 1, 256 | 4<<16, 1, 0,
	} {
		if got := binary.LittleEndian.Uint32(data[i*4:]); got != want {
			t.Fatalf("offset %d got %d want %d", i*4, got, want)
		}
	}
}

func TestVerification(t *testing.T) {
	for _, dtype := range []string{"fp16", "bf16"} {
		for _, mode := range []string{"plain", "add"} {
			checkVerification(t, dtype, mode)
		}
	}
}

func checkVerification(t *testing.T, dtype, mode string) {
	t.Helper()
	p := Parameters{1, 1024, dtype, mode}
	out := make([]byte, p.Hidden*2)
	var residual []byte
	if mode == "add" {
		residual = make([]byte, len(out))
	}
	store := func(buf []byte, i int, v float64) {
		bits := bitops.Float64ToFloat16(v)
		if dtype == "bf16" {
			bits = uint16(math.Float32bits(float32(v)) >> 16)
		}
		binary.LittleEndian.PutUint16(buf[i*2:], bits)
	}
	z := make([]float64, p.Hidden)
	sum := float64(0)
	for i := range z {
		z[i] = float64(librarydata.Value(i, 1))
		if mode == "add" {
			z[i] += float64(librarydata.Value(i, 3))
			store(residual, i, z[i])
		}
		sum += z[i] * z[i]
	}
	for i := range z {
		store(out, i, z[i]*(1+float64(librarydata.Value(i, 2)))/math.Sqrt(sum/float64(p.Hidden)+1e-5))
	}
	if err := p.verify(out, residual); err != nil {
		t.Fatal(err)
	}
	if mode == "add" {
		residual[0] ^= 1
		if err := p.verify(out, residual); err == nil || !strings.Contains(err.Error(), " mismatch:") {
			t.Fatalf("expected residual mismatch, got %v", err)
		}
		residual[0] ^= 1
	}
	binary.LittleEndian.PutUint16(out[6:], 0x7fff)
	if err := p.verify(out, residual); err == nil || !strings.Contains(err.Error(), " mismatch:") {
		t.Fatalf("expected output mismatch for NaN, got %v", err)
	}
}

func TestPinnedObject(t *testing.T) {
	path := os.Getenv("AITER_RMSNORM_HSACO")
	if path == "" {
		t.Skip("set AITER_RMSNORM_HSACO to test the pinned AITER image")
	}
	for _, hidden := range []int{4095, 4096} {
		for _, dtype := range []string{"fp16", "bf16"} {
			for _, mode := range []string{"plain", "add"} {
				p := Parameters{1, hidden, dtype, mode}
				if _, err := p.code(path); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

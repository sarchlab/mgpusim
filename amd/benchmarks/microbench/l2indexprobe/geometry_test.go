package l2indexprobe

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestLaunchABI(t *testing.T) {
	code := insts.LoadKernelCodeObjectFromBytes(object, kernelName)
	if code == nil || code.KernargSegmentByteSize != 24 || binary.Size(kernelArgs{}) != 24 {
		t.Fatal("expected two 64-bit addresses and two 32-bit scalars")
	}
}

func TestInvalidParameters(t *testing.T) {
	for _, p := range []Parameters{
		{"bad", "tile", 1, "", -1}, {"xor", "bad", 17, "", -1}, {"spread", "single", 0, "", -1},
		{"modulo", "tile", 25, "", -1},
		{"xor", "single", 56, "fast", 0}, {"spread", "tile", 64, "slow", 0}, {"xor", "tile", 64, "other", 0},
		{"xor", "tile", 64, "fast", -1}, {"xor", "tile", 64, "fast", 32}, {"xor", "tile", 1, "", 0},
		{"xor", "tile", 55, "fast", 0}, {"xor", "tile", 81, "slow", 1}, {"xor", "tile", 129, "fast", 31},
	} {
		if p.Validate() == nil {
			t.Fatalf("unexpectedly accepted %+v", p)
		}
	}
}

func TestAllRings(t *testing.T) {
	for _, pattern := range []string{"modulo", "xor", "spread"} {
		for _, layout := range []string{"single", "tile", "tile_shifted"} {
			for n := 1; n <= 24; n++ {
				checkRing(t, Parameters{pattern, layout, n, "", -1})
			}
		}
	}
}

func checkRing(t *testing.T, p Parameters) {
	t.Helper()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	offsets := p.offsets()
	lines, steps := 32, uint32(8193)
	if p.Layout == "single" {
		lines, steps = 1, 2049
	}
	if len(offsets) != p.BaseCount*lines || p.steps() != steps {
		t.Fatalf("wrong ring or walk length for %+v", p)
	}
	seen := map[uint32]bool{}
	for _, offset := range offsets {
		if offset >= bufferBytes || offset%128 != 0 || seen[offset] {
			t.Fatalf("invalid offset %d in %+v", offset, p)
		}
		seen[offset] = true
	}
	data := ring(offsets, bufferBytes)
	current := offsets[0]
	var sum uint32
	for range steps {
		current = data[current/4]
		sum += current
	}
	if got := [2]uint32{current, sum}; got != p.expected() {
		t.Fatalf("%+v: got %v, want %v", p, got, p.expected())
	}
}

func TestHardwareVectors(t *testing.T) {
	// Final offset and 32-bit sum from the GPU Benchmarks manifest.
	for p, want := range map[Parameters][2]uint32{
		{"modulo", "tile", 17, "", -1}:         {4194432, 20385920},
		{"xor", "single", 17, "", -1}:          {2377728, 28534784},
		{"xor", "tile", 17, "", -1}:            {4227200, 146739328},
		{"xor", "tile_shifted", 17, "", -1}:    {4358272, 1220612224},
		{"spread", "tile_shifted", 24, "", -1}: {2529920, 389402880},
	} {
		if got := p.expected(); got != want {
			t.Errorf("%+v: got %v, want %v", p, got, want)
		}
	}
}

func TestPlacementRings(t *testing.T) {
	for _, layout := range []string{"tile", "tile_shifted"} {
		for _, cohort := range []string{"fast", "slow"} {
			for n := 56; n <= 128; n++ {
				if n > 80 && n%16 != 0 {
					continue
				}
				checkWindow(t, Parameters{"xor", layout, n, cohort, 8})
			}
		}
	}
}

func checkWindow(t *testing.T, p Parameters) {
	t.Helper()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	offsets := p.offsets()
	if len(offsets) != 32*p.BaseCount || p.steps() != 65537 {
		t.Fatalf("wrong walk size for %+v", p)
	}
	for k, offset := range offsets {
		i, j := k%p.BaseCount, k/p.BaseCount
		want := (64*i+i/2)*4096 + 128*j
		if p.Layout == "tile_shifted" {
			want += 128 << 10
		}
		if int(offset) != want || offset >= windowBytes {
			t.Fatalf("offset %d for %+v: got %d, want %d", k, p, offset, want)
		}
	}
}

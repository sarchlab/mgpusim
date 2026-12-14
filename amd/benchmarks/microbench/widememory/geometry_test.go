package widememory

import "testing"

func TestSustainedStoreCoverage(t *testing.T) {
	for _, footprint := range []string{"per_group", "per_wave"} {
		p := Parameters{Sustained: true, Operation: "write", NumWaves: 16, Footprint: footprint, Burst: 0, Count: 64}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		data, out := p.expectedBuffers()
		for i, got := range data[:len(data)-1] {
			wave := i / (p.layout() / 4)
			tid := wave*64 + i/4%64
			want := uint32(tid<<8 | i%4)
			if got != want {
				t.Fatalf("%s word %d: got %#x, want %#x", footprint, i, got, want)
			}
		}
		if data[len(data)-1] != guardWord || out[len(out)-1] != guardWord {
			t.Fatalf("%s: write corrupted a guard", footprint)
		}
	}
}

func TestWideVariants(t *testing.T) {
	for _, width := range []int{1, 2, 3, 4, 8} {
		p := Parameters{Operation: "write", NumWaves: 16, Width: width, Stride: 128, Count: 1}
		data, _ := p.expectedBuffers()
		if got := data[32+width-1]; got != 1<<16+uint32(width-1) {
			t.Fatalf("x%d second lane payload = %#x", width, got)
		}
		if data[width] != ^uint32(0) || data[len(data)-1] != guardWord {
			t.Fatalf("x%d overwrote padding", width)
		}
	}
}

// The kernels take any stride of whole dwords from the packed one, where the
// lanes are contiguous, to eight lines.
func TestWideStrides(t *testing.T) {
	for stride, valid := range map[int]bool{16: true, 20: true, 132: true, 1024: true, 12: false, 18: false, 1028: false} {
		p := Parameters{Operation: "write", NumWaves: 16, Width: 4, Stride: stride, Count: 8}
		if err := p.Validate(); (err == nil) != valid {
			t.Fatalf("dwordx4 at %d B: %v", stride, err)
		}
		if !valid {
			continue
		}
		data, _ := p.expectedBuffers()
		if got := data[63*stride/4+3]; got != 63<<16+3 {
			t.Fatalf("dwordx4 at %d B: last lane payload = %#x", stride, got)
		}
	}
}

func TestWideReadChecksum(t *testing.T) {
	p := Parameters{Operation: "read", NumWaves: 2, Width: 3, Stride: 32, Count: 8}
	data, out := p.expectedBuffers()
	// Lane 1 reads words 8, 9 and 10. Only the first word is summed each round.
	want := 8*data[8] + data[9] + data[10]
	if out[1] != want || out[65] != want {
		t.Fatalf("lane 1 sums %#x, %#x, want %#x", out[1], out[65], want)
	}
}

func TestSustainedReadChecksum(t *testing.T) {
	for _, tc := range []struct {
		footprint             string
		firstWave, secondWave uint32
	}{
		{"per_group", 0xa2deb7da, 0xa2dfafda},
		{"per_wave", 0xa2da5bda, 0xa2cadbda},
	} {
		p := Parameters{Sustained: true, Operation: "read", NumWaves: 16, Footprint: tc.footprint, Count: 64}
		_, out := p.expectedBuffers()
		// Lane zero sums 124 distinct destination registers after the final tile.
		if out[0] != tc.firstWave || out[64] != tc.secondWave {
			t.Errorf("%s: lane zero sums %#x, %#x", tc.footprint, out[0], out[64])
		}
	}
}

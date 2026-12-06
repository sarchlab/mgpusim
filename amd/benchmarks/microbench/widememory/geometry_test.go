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

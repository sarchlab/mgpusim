package trace

import "testing"

func lanes(base, stride uint64, n int) []uint64 {
	a := make([]uint64, n)
	for i := range a {
		a[i] = base + uint64(i)*stride
	}

	return a
}

func TestSharedWavefronts(t *testing.T) {
	cases := []struct {
		name  string
		addrs []uint64
		width int
		want  int
	}{
		{"consecutive words", lanes(0x1000, 4, 32), 4, 1},
		{"broadcast", lanes(0x1000, 0, 32), 4, 1},
		{"stride 2 words", lanes(0x1000, 8, 32), 4, 2},
		{"stride 32 words", lanes(0x1000, 128, 32), 4, 32},
		{"stride 33 words (padded)", lanes(0x1000, 132, 32), 4, 1},
		{"64-bit consecutive", lanes(0x1000, 8, 32), 8, 2},
		{"128-bit consecutive", lanes(0x1000, 16, 32), 16, 4},
		{"half warp", lanes(0x1000, 4, 16), 4, 1},
	}
	for _, c := range cases {
		if got := SharedWavefronts(c.addrs, c.width); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestExtractInstSharedWavefronts(t *testing.T) {
	cases := []struct {
		line string
		want int
	}{
		// base + stride 4: conflict free
		{"0100 ffffffff 1 R4 LDS 1 R2 4 1 0x7efb00000000 4 0", 1},
		// base + stride 128 bytes: every lane in the same bank
		{"0100 ffffffff 0 STS 2 R2 R3 4 1 0x7efb00000000 128 0", 32},
		// base + deltas: lanes 0-3 at 0, 128, 256, 384 -> one bank, 4 words
		{"0100 0000000f 1 R4 LDS 1 R2 4 2 0x7efb00000000 128 128 128 0", 4},
		// full list: two lanes in bank 0 (words 0 and 32)
		{"0100 00000003 1 R4 LDS 1 R2 4 0 0x7efb00000000 0x7efb00000080 0", 2},
		// a global load is not a shared access
		{"0100 ffffffff 1 R4 LDG.E 1 R2 4 1 0x7f0000000000 128 0", 0},
	}
	for _, c := range cases {
		if got := extractInst(c.line, 0).SharedWavefronts; got != c.want {
			t.Errorf("%q: got %d, want %d", c.line, got, c.want)
		}
	}
}

func TestSharedAtomicWavefronts(t *testing.T) {
	if got := SharedAtomicWavefronts(lanes(0x1000, 0, 32)); got != 32 {
		t.Errorf("32 lanes on one word: got %d, want 32", got)
	}

	if got := SharedAtomicWavefronts(lanes(0x1000, 4, 32)); got != 1 {
		t.Errorf("32 lanes on 32 banks: got %d, want 1", got)
	}
}

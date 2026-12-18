package smsp

import "testing"

// HashAddress is one-to-one, keeps the line offset, and spreads a
// power-of-two stride over many L2 banks.
func TestHashAddress(t *testing.T) {
	seen := map[uint64]bool{}
	for line := uint64(0); line < 1<<16; line++ {
		h := HashAddress(line<<7|5, 7)
		if h&127 != 5 {
			t.Fatalf("line %d: offset changed (%#x)", line, h)
		}
		if seen[h] {
			t.Fatalf("line %d: collision at %#x", line, h)
		}
		seen[h] = true
	}

	banks := map[uint64]bool{}
	for i := uint64(0); i < 256; i++ { // a column walk: 8 KiB stride
		banks[HashAddress(i*8192, 7)>>7%50] = true
	}
	if len(banks) < 40 {
		t.Errorf("8 KiB stride reaches %d of 50 banks", len(banks))
	}
}

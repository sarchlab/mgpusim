package stridedtile

import "testing"

func TestLanePermutation(t *testing.T) {
	for _, pitch := range []int{448, 512} {
		l := Layout{8, pitch, "linear"}
		p := Layout{8, pitch, "interleave"}
		for i := range 64 {
			want := i/8*pitch + i%8*4
			if l.Offset(i) != want || p.Offset(i/16*16+2*(i%8)+(i/8)%2) != want {
				t.Fatalf("lane %d, pitch %d", i, pitch)
			}
		}
		if p.Span() != 7*pitch+32 || l.Span() != p.Span() || l.LogWidth() != 3 {
			t.Fatal("wrong span or shift")
		}
	}
}

func TestTileRestrictions(t *testing.T) {
	l := Layout{8, 448, "interleave"}
	if err := l.Validate("tile", 16, 4, "shared", false); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		l.Validate("page", 16, 4, "shared", false),
		l.Validate("tile", 16, 4, "private", false),
		l.Validate("tile", 16, 4, "shared", true),
		l.Validate("tile", 1, 8, "shared", false),
		l.Validate("tile", 4, 4, "shared", false),
	} {
		if err == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
}

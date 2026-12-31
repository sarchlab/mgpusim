package trace

import (
	"fmt"
	"slices"
	"testing"
)

func TestGlobalLines(t *testing.T) {
	seq := func(base, stride uint64, n int) []uint64 {
		a := make([]uint64, n)
		for i := range a {
			a[i] = base + uint64(i)*stride
		}
		return a
	}
	cases := []struct {
		name    string
		addrs   []uint64
		width   int
		lines   int
		sectors int // total over all lines
	}{
		{"coalesced 4B", seq(0x1000, 4, 32), 4, 1, 4},
		{"coalesced 8B", seq(0x1000, 8, 32), 8, 2, 8},
		{"coalesced 16B", seq(0x1000, 16, 32), 16, 4, 16},
		{"misaligned 4B", seq(0x1010, 4, 32), 4, 2, 5},
		{"stride 8B", seq(0x1000, 8, 32), 4, 2, 8},
		{"column walk", seq(0x1000, 4096, 32), 4, 32, 32},
		{"broadcast", seq(0x1000, 0, 32), 4, 1, 1},
		{"one lane", []uint64{0x1234}, 4, 1, 1},
		{"crossing a sector", []uint64{0x101e}, 4, 1, 2},
	}
	for _, c := range cases {
		got := GlobalLines(c.addrs, c.width)
		sectors := 0
		for _, e := range got {
			if LineAddress(e)%GlobalLineSize != 0 {
				t.Errorf("%s: line %#x not aligned", c.name, LineAddress(e))
			}
			sectors += LineSectors(e)
		}
		if len(got) != c.lines || sectors != c.sectors {
			t.Errorf("%s: %d lines %d sectors, want %d and %d", c.name, len(got), sectors, c.lines, c.sectors)
		}
	}
}

func TestLineSectorRange(t *testing.T) {
	lo, hi := LineSectorRange(0x1000 | 0b0110)
	if lo != 0x1020 || hi != 0x1060 {
		t.Errorf("sectors 1-2 of 0x1000: [%#x, %#x)", lo, hi)
	}
}

func TestExtractInstGlobalLines(t *testing.T) {
	cases := []struct {
		line  string
		lines int
	}{
		{"00a0 ffffffff 1 R4 LDG.E 1 R4 4 1 0x7fb0fc430e00 4 0", 1},
		{"00a0 ffffffff 1 R4 LDG.E 1 R4 4 1 0x7fb0fc430e00 4096 0", 32},
		{"00f0 0000000f 0 STG.E.64 2 R6 R9 8 2 0x7fb0fc461c00 8 8 8 0", 1},
		{"00f0 00000003 0 STG.E 2 R6 R9 4 0 0x7fb0fc461c00 0x7fb0fc471c00 0", 2},
		{"00a0 00000000 1 R4 LDG.E 1 R4 4 1 0x1000 4 0", 0},
		{"00a0 00000000 1 R4 LDG.E 1 R4 4 2 0x0 0", 0},
		{"00f0 00000007 0 STG.E 2 R6 R9 4 0 0x1000 0x80001000 0x80001080 0", 3},
		{"0030 ffffffff 1 R6 IMAD 2 R6 R3 0 0", 0},
	}
	for _, c := range cases {
		inst := extractInst(c.line, 0)
		got := 0
		if IsGlobalMemOpcode(string(inst.OpCode)) {
			got = len(GlobalLines(LaneAddresses(inst), inst.MemWidth))
		}
		if got != c.lines {
			t.Errorf("%q: %d lines, want %d", c.line, got, c.lines)
		}
	}
}

// Lane addresses further apart than a signed 32-bit delta, in either
// direction, must all survive parsing.
func TestExtractInstLaneAddressesBeyondInt32(t *testing.T) {
	for _, want := range [][]uint64{
		{0x1000, 0x80001000, 0x80001080},
		{0x1000, 0x80000fff}, // delta math.MaxInt32
		{0x80001000, 0x1000}, // delta math.MinInt32
		{0x80001001, 0x1000}, // one below math.MinInt32
		{0x7fb0fc461c00, 0x1000, 0x7fb0fc461c00},
	} {
		line := fmt.Sprintf("00f0 %08x 0 STG.E 2 R6 R9 4 0", 1<<len(want)-1)
		for _, a := range want {
			line += fmt.Sprintf(" %#x", a)
		}

		got := LaneAddresses(extractInst(line+" 0", 0))
		if !slices.Equal(got, want) {
			t.Errorf("%q: addresses %#x, want %#x", line, got, want)
		}
	}
}

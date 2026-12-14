package cu

import (
	"encoding/binary"
	"testing"
)

// gfx942 encodings of an instruction_pointer_chase node, which computes the
// address of the next node from the anchor in s[4:5] and jumps to it.
const (
	encSGetPC    = uint32(0xBE841C00) // s_getpc_b64 s[4:5]
	encSCount    = uint32(0x800B810B) // s_add_u32 s11, s11, 1
	encSTargetLo = uint32(0x8006FF04) // s_add_u32 s6, s4, <literal>
	encSTargetHi = uint32(0x82078005) // s_addc_u32 s7, s5, 0
	encSSetPC    = uint32(0xBE801D06) // s_setpc_b64 s[6:7]
)

// chaseNodes returns two chase nodes, one cache line apart, that jump to each
// other, behind an entry that takes the anchor, and the offsets of the nodes.
func chaseNodes() (code []byte, nodes [2]uint64) {
	const anchor = 4
	nodes = [2]uint64{64, 128}
	words := make([]uint32, 48)
	for i := range words {
		words[i] = encSNop[0]
	}
	words[0] = encSGetPC
	for i, at := range nodes {
		next := nodes[1-i]
		copy(words[at/4:], []uint32{encSCount, encSTargetLo, uint32(next - anchor), encSTargetHi, encSSetPC})
	}
	code = make([]byte, 4*len(words))
	for i, w := range words {
		binary.LittleEndian.PutUint32(code[4*i:], w)
	}

	return code, nodes
}

// A hop of the instruction chase is three scalar ALU instructions and
// s_setpc_b64. With the MI300X issue timing and resident code it takes 36
// cycles when the jump requests its target as a direct branch does, and 40,
// which is what MI300X takes at every footprint, when the target of an
// indirect jump is requested one issue turn later.
func TestIndirectJumpRequestsItsTargetATurnLater(t *testing.T) {
	for _, tc := range []struct{ wait, hop int }{{0, 36}, {4, 40}} {
		spec := mi300xFetchSpec()
		spec.IndirectJumpFetchCycles = tc.wait
		code, nodes := chaseNodes()
		h := newFetchHarness(t, spec, code, 1)
		for range 1200 {
			h.step()
		}
		jump := func(node int) []uint64 { return h.issueCycles(0, h.base+nodes[node]+16) }
		first, second := jump(0), jump(1)
		if len(first) < 10 || len(second) < 10 {
			t.Fatalf("wait %d: the chase made %d and %d jumps", tc.wait, len(first), len(second))
		}
		for i := 4; i < 10; i++ {
			if d := second[i] - first[i]; d != uint64(tc.hop) {
				t.Fatalf("wait %d: hop %d took %d cycles, want %d", tc.wait, i, d, tc.hop)
			}
			if d := first[i+1] - first[i]; d != uint64(2*tc.hop) {
				t.Fatalf("wait %d: two hops took %d cycles, want %d", tc.wait, d, 2*tc.hop)
			}
		}
	}
}

// A direct branch is not held back: its target still issues 20 cycles later.
func TestDirectBranchIgnoresTheIndirectJumpWait(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IndirectJumpFetchCycles = 4
	period, _ := loopPeriod(t, spec, loopKernel{0, "JSCB"}, 0)
	if period != 52 {
		t.Fatalf("a loop of two taken direct branches takes %d cycles, want 52", period)
	}
}

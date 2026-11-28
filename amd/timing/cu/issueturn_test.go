package cu

import (
	"encoding/binary"
	"testing"
)

// straightLine is n copies of an instruction and an s_endpgm.
func straightLine(enc []uint32, n int) []byte {
	var code []byte
	for range n {
		for _, w := range enc {
			code = binary.LittleEndian.AppendUint32(code, w)
		}
	}

	return binary.LittleEndian.AppendUint32(code, encEndPgm[0])
}

// newOneSIMDHarness is a fetch harness whose waves all run on SIMD 0, oldest
// first in the order of h.waves, so that they share its issue turns.
func newOneSIMDHarness(t *testing.T, code []byte, numWaves int) *fetchHarness {
	t.Helper()
	h := newFetchHarness(t, mi300xFetchSpec(), code, numWaves)
	for i, w := range h.waves {
		h.cu.WfPools[i%numWfPools].RemoveWf(w)
	}
	for _, w := range h.waves {
		w.execution().SIMDID = 0
		h.cu.WfPools[0].AddWf(w)
	}

	return h
}

// issuesPerTurn runs the harness until its work-group finishes and returns,
// for every cycle in which a wave issued an instruction of the code before
// the closing s_endpgm, the waves that issued one then.
func (h *fetchHarness) issuesPerTurn() map[uint64][]int {
	h.t.Helper()
	h.retiredAt(20000)

	endPgm := h.base + uint64(len(h.code)) - 4
	turns := make(map[uint64][]int)
	for wave, records := range h.issues {
		for _, r := range records {
			if r.addr != endPgm {
				turns[r.cycle] = append(turns[r.cycle], wave)
			}
		}
	}

	return turns
}

// mostPerTurn returns the largest number of waves that issued in one cycle.
func mostPerTurn(turns map[uint64][]int) int {
	most := 0
	for _, waves := range turns {
		most = max(most, len(waves))
	}

	return most
}

// Special instructions run in no execution unit and take no slot of the turn:
// every wave of a SIMD issues an s_nop in each of the SIMD's turns, whatever
// the other waves issue. The waves' first blocks arrive a cycle apart, so the
// last wave starts one turn after the first.
func TestSNopTakesNoSlotOfTheTurn(t *testing.T) {
	const n = 12
	h := newOneSIMDHarness(t, straightLine(encSNop, n), 4)
	turns := h.issuesPerTurn()
	for wave, records := range h.issues {
		for i := 1; i < n; i++ {
			if gap := records[i].cycle - records[i-1].cycle; gap != numWfPools {
				t.Fatalf("wave %d issued s_nop %d cycles apart, want every turn: %v", wave, gap, records)
			}
		}
	}
	if got := mostPerTurn(turns); got != 4 {
		t.Fatalf("at most %d waves issued an s_nop in one turn, want 4", got)
	}
	if len(turns) != n+1 {
		t.Fatalf("%d issue turns, want %d", len(turns), n+1)
	}
}

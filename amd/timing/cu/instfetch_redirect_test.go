package cu

import "testing"

// The target of a taken branch gets the compute unit's one block request of
// the cycle before any read-ahead. With four waves on every SIMD, each in a
// loop of two taken branches, the waves ask for about as many blocks as there
// are cycles, and every wave still issues each branch target 20 cycles after
// the branch, as a wave alone does, for 52 cycles per iteration.
func TestBranchTargetFetchesBeforeReadAhead(t *testing.T) {
	code, branchOffset := loopKernel{0, "JSCB"}.code(0)
	// The code runs on past the loop, so that the read-ahead blocks are real.
	code = append(code, sNopBytes(96)...)

	const numWaves = 16
	h := newFetchHarness(t, mi300xFetchSpec(), code, numWaves)
	jump, target, back := h.base, h.base+4, h.base+branchOffset
	const iterations = 12
	for range 1200 {
		h.step()
	}

	for wave := range numWaves {
		jumps, targets, backs := h.issueCycles(wave, jump), h.issueCycles(wave, target), h.issueCycles(wave, back)
		if len(backs) <= iterations {
			t.Fatalf("wave %d ran only %d iterations", wave, len(backs))
		}
		for i := 4; i < iterations; i++ {
			if d := targets[i] - jumps[i]; d != 20 {
				t.Fatalf("wave %d, iteration %d: the s_branch target issued %d cycles after it, want 20", wave, i, d)
			}
			if d := jumps[i+1] - backs[i]; d != 20 {
				t.Fatalf("wave %d, iteration %d: the loop head issued %d cycles after the branch back, want 20",
					wave, i, d)
			}
			if d := backs[i+1] - backs[i]; d != 52 {
				t.Fatalf("wave %d, iteration %d took %d cycles, want 52", wave, i, d)
			}
		}
	}
}

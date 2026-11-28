package cu

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
)

// v_and_b32_sdwa v2, 1, v6: a complete gfx942 instruction whose scalar-flagged
// constant source the decoder does not support.
var encVAndSdwaUnsupported = []uint32{0x26040CF9, 0x06860681}

// codeWithInstAt is s_nop instructions up to the offset, the instruction, and
// an s_endpgm.
func codeWithInstAt(offset int, enc []uint32) []byte {
	code := sNopBytes(offset)
	for _, w := range enc {
		code = binary.LittleEndian.AppendUint32(code, w)
	}

	return binary.LittleEndian.AppendUint32(code, encEndPgm[0])
}

// secondBlockArrives is the cycle until which the tests below keep back the
// reply to the second fetch block, which holds the second half of an
// instruction at offset 28.
const secondBlockArrives = 200

// holdSecondBlock keeps back the second block until secondBlockArrives.
func holdSecondBlock(h *fetchHarness) {
	h.hold = func(read memprotocol.ReadReq) bool {
		return read.Address == h.base+32 && read.AccessByteSize == 32 && h.cycle() < secondBlockArrives
	}
}

// runUntilError steps the harness until the simulation stops with an error
// or the work-group finishes, and returns the error.
func runUntilError(h *fetchHarness, limit int) error {
	for range limit {
		if err := h.tryStep(); err != nil {
			return err
		}
		if h.retired() {
			break
		}
	}

	return nil
}

// An instruction that the decoder rejects as unsupported stops the timing
// simulation with an error that names its PC and the reason, instead of
// leaving its wavefront waiting. When its halves lie in two fetch blocks,
// that happens once the second half has arrived, not before.
func TestUnsupportedInstructionStopsTheSimulation(t *testing.T) {
	for _, offset := range []int{0, 28} {
		t.Run(fmt.Sprintf("offset %d", offset), func(t *testing.T) {
			h := newFetchHarness(t, mi300xFetchSpec(), codeWithInstAt(offset, encVAndSdwaUnsupported), 1)
			holdSecondBlock(h)
			err := runUntilError(h, 400)
			if err == nil {
				t.Fatalf("the simulation ran on; the work-group finished: %v", h.retired())
			}
			pc := fmt.Sprintf("PC=0x%x", h.base+uint64(offset))
			if !strings.Contains(err.Error(), pc) ||
				!strings.Contains(err.Error(), "unsupported SDWA scalar source 129") {
				t.Fatalf("the simulation stopped with %q, want the PC %s and the decode error", err, pc)
			}
			if offset == 28 && h.cycle() < secondBlockArrives {
				t.Fatalf("stopped at cycle %d, before the second half arrived at %d", h.cycle(), secondBlockArrives)
			}
		})
	}
}

// A supported 8-byte instruction whose halves lie in two fetch blocks is not
// an error while only the first half is there: the wavefront waits for the
// second block and then issues it.
func TestInstructionSplitAcrossBlocksWaitsAndDecodes(t *testing.T) {
	const offset = 28
	h := newFetchHarness(t, mi300xFetchSpec(), codeWithInstAt(offset, encVAndSdwaS), 1)
	holdSecondBlock(h)
	if err := runUntilError(h, 400); err != nil {
		t.Fatal(err)
	}
	if !h.retired() {
		t.Fatal("the work-group did not finish")
	}

	split := h.issueCycles(0, h.base+offset)
	if len(split) != 1 || split[0] < secondBlockArrives {
		t.Fatalf("the split instruction issued at cycles %v, want once, after its second half arrived at %d",
			split, secondBlockArrives)
	}
}

package cu

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

func TestEffectiveInstructionRegions(t *testing.T) {
	for _, c := range []struct{ base, pages, page, start uint64 }{
		{0, 7, 3, 0}, {0, 7, 4, 4}, {0, 7, 5, 5}, {0, 8, 5, 0},
		{4, 8, 5, 4}, {0, 16, 13, 0}, {0, 32, 19, 16},
	} {
		var p instructionTranslation
		base := c.base * codePage
		if !p.configure(base+256, 256, c.pages*codePage-3) {
			t.Fatal("rejected valid image")
		}
		if got := p.region(base + c.page*codePage + 256); got != base+c.start*codePage {
			t.Errorf("%+v: region at %#x", c, got)
		}
	}
	var p instructionTranslation
	if p.configure(1, 0, 256) || p.configure(0, 256, 512) || p.configure(0, 0, 0) || p.configure(0, 0, ^uint64(0)) {
		t.Fatal("accepted an invalid mapping")
	}
}

func TestInstructionUploadWithLargeOffset(t *testing.T) {
	var p instructionTranslation
	const upload, offset, size = uint64(0x801000), uint64(0xa01000), uint64(0xd00000)
	if !p.configure(upload, offset, size) || p.Base != 0 || p.End != upload+size-offset ||
		p.region(upload) != 0x800000 || p.region(upload+65536) != 0x810000 {
		t.Fatalf("large symbol mapping: %+v", p)
	}
}

func TestPartialWindowCostDependsOnAlignedRange(t *testing.T) {
	spec := InstructionTranslationSpec{PageBits: 21, RegionCycles: 20, WindowCycles: 80, OnlyPartialWindows: true}
	// The same 80 KiB image contains two complete windows and one partial.
	// At +16 KiB the middle windows still align, but the first does not.
	for _, c := range []struct{ base, from, to, cost uint64 }{
		{0, 0, 8, 20}, {0, 0, 16, 100}, {4, 5, 8, 20}, {4, 8, 5, 100},
	} {
		var p instructionTranslation
		if !p.configure(c.base*codePage, 0, 20*codePage) {
			t.Fatal("mapping")
		}
		from, to := c.from*codePage, c.to*codePage
		p.start(p.region(from), from, spec, nil, timing.GHz, 0)
		r := p.start(p.region(to), to, spec, nil, timing.GHz, 0)
		if got := timing.GHz.Cycle(r); got != c.cost {
			t.Fatalf("%+v: cost %d", c, got)
		}
	}
}

func TestSpeculativeRegionLookup(t *testing.T) {
	var r regionCandidate
	if r.start(0, 0, 20) != 20 || r.start(0, 0, 25) != 20 || r.start(0, 1, 30) != 30 || r.start(1024, 1, 40) != 40 {
		t.Fatal("wrong stream reused speculative progress")
	}
}

func TestInstructionWindowOverlap(t *testing.T) {
	const f = timing.GHz
	spec := InstructionTranslationSpec{PageBits: 21, RegionCycles: 20, WindowCycles: 80}
	var p instructionTranslation
	if !p.configure(4*codePage, 0, 7*codePage) {
		t.Fatal("mapping")
	}
	lookup := func(addr, cycle uint64) uint64 {
		return f.Cycle(p.start(p.region(addr), addr, spec, nil, f, timing.VTimeInPicoSec(cycle)*f.Period()))
	}
	if lookup(4*codePage, 10) != 10 || lookup(8*codePage, 30) != 130 || lookup(9*codePage, 50) != 130 ||
		lookup(10*codePage, 150) != 170 {
		t.Fatal("native lookup or overlapping window charged twice")
	}
}

func runInstructionTranslationSplit(t *testing.T, enabled, warm bool, checkpoint uint64) ([]uint64, uint64) {
	t.Helper()
	spec := mi300xFetchSpec()
	spec.InstPrefetchLines = 0
	if enabled {
		spec.InstructionTranslation = InstructionTranslationSpec{PageBits: 21, RegionCycles: 40, WindowCycles: 80}
	}
	code, _ := (loopKernel{28, "Vv"}).code(0)
	h := newFetchHarness(t, spec, code, 4)
	h.base += 8*codePage - 32
	h.wg.raw().Packet.Packet.KernelObject = h.base
	h.wg.raw().CodeObject.Meta.ImageOffset = 4*codePage - 32
	h.wg.raw().CodeObject.Meta.ImageEnd = 7 * codePage
	for _, w := range h.waves {
		w.SetPC(h.base)
	}
	var req protocol.MapWGReq
	if warm {
		req.InstructionWindows = protocol.InstructionWindows{h.base + 32}
	}
	h.wg.state().Request.Payload = req
	h.checkpointAt = checkpoint
	if checkpoint == 0 {
		h.runEventDriven(300)
	} else {
		h.retiredAt(300)
	}
	if !h.retired() {
		t.Fatal("stalled fetch")
	}
	var at []uint64
	for i := range h.waves {
		cycles := h.issueCycles(i, h.base+28)
		if len(cycles) != 1 {
			t.Fatalf("wave %d issued at %v", i, cycles)
		}
		at = append(at, cycles[0])
	}
	for i, msg := range h.port.sent {
		if msg.Payload.(memprotocol.ReadReq).Address == h.base+32 {
			return at, h.sentAt[i]
		}
	}
	t.Fatal("no request for second block")
	return nil, 0
}

// A real 8-byte instruction begins one word before an unseen page. The
// requests for its high word must wait, even after checkpoint/restore.
// All four waves should still retire on their own SIMD turns.
func TestInstructionTranslationSplit(t *testing.T) {
	native, nativeAt := runInstructionTranslationSplit(t, false, false, 0)
	cold, coldAt := runInstructionTranslationSplit(t, true, false, 0)
	warm, warmAt := runInstructionTranslationSplit(t, true, true, 0)
	t.Logf("second block requested at native=%d warm=%d cold=%d", nativeAt, warmAt, coldAt)
	t.Logf("split instruction issued at native=%v warm=%v cold=%v", native, warm, cold)
	if coldAt != warmAt+80 || warmAt != nativeAt+40 {
		t.Fatalf("requests: native=%d cold=%d warm=%d", nativeAt, coldAt, warmAt)
	}
	restored, restoredAt := runInstructionTranslationSplit(t, true, false, 80)
	if !slices.Equal(cold, restored) || coldAt != restoredAt {
		t.Fatal("checkpoint changed outstanding translation")
	}
	for i := range cold {
		// The first lookup overlaps work in the already resident block.
		if cold[i] != warm[i]+80 || warm[i] <= native[i] || warm[i] >= native[i]+40 {
			t.Fatalf("unexpected split instruction cycles: native=%v cold=%v warm=%v", native, cold, warm)
		}
	}
}

// The branch skips the rest of its block. Its target is in a new region
// of the same window, so only the region lookup adds to the normal redirect.
func TestInstructionTranslationTakenBranch(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.InstPrefetchLines = 0
	spec.InstructionTranslation = InstructionTranslationSpec{PageBits: 21, RegionCycles: 40, WindowCycles: 80}
	code, _ := (loopKernel{32, "v"}).code(0)
	binary.LittleEndian.PutUint32(code, sBranch|7)
	h := newFetchHarness(t, spec, code, 1)
	h.base += 4*codePage - 32
	h.wg.raw().Packet.Packet.KernelObject = h.base
	h.wg.raw().CodeObject.Meta.ImageOffset = 4*codePage - 32
	h.wg.raw().CodeObject.Meta.ImageEnd = 7 * codePage
	h.wg.state().Request.Payload = protocol.MapWGReq{}
	h.waves[0].SetPC(h.base)
	h.runEventDriven(200)
	branch, target := h.issueCycles(0, h.base), h.issueCycles(0, h.base+32)
	if !h.retired() || len(branch) != 1 || len(target) != 1 || target[0]-branch[0] != 20+40 {
		t.Fatalf("branch issued at %v, target at %v", branch, target)
	}
}

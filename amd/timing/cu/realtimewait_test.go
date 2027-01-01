package cu

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

const (
	realtime  = uint32(0xc0940100) // s_memrealtime s[4:5], followed by a zero word
	realtime2 = uint32(0xc0940180) // s_memrealtime s[6:7]
	partial   = uint32(0xbf8cc17f) // s_waitcnt lgkmcnt(1)
	drainLGKM = uint32(0xbf8cc07f) // s_waitcnt lgkmcnt(0)
)

func TestRealtimeWait(t *testing.T) {
	const (
		mov = uint32(0xbe8a000a) // s_mov_b32 s10, s10
	)
	for _, tc := range []struct {
		name   string
		cycles int
		words  []uint32
		want   uint64
	}{
		{"disabled", 0, []uint32{drainLGKM}, 8},
		{"configured", 28, []uint32{drainLGKM}, 28},
		{"immediate wait", 40, []uint32{drainLGKM}, 40},
		{"no wait", 40, []uint32{mov}, 8},
		{"partial wait", 40, []uint32{partial}, 8},
		{"allows two", 40, []uint32{0xbf8cc27f}, 8},
		{"two clocks partial", 40, []uint32{realtime2, 0, partial}, 40},
		{"two clocks drain", 40, []uint32{realtime2, 0, drainLGKM}, 44},
		{"partial then drain", 40, []uint32{partial, drainLGKM}, 40},
		{"independent scalar work", 40, []uint32{mov, mov, mov, mov, drainLGKM}, 40},
		{"hidden by work", 40, []uint32{mov, mov, mov, mov, mov, mov, mov, mov, mov, mov, drainLGKM}, 48},
		{"second drain", 40, []uint32{drainLGKM, drainLGKM}, 44},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := mi300xFetchSpec()
			spec.IssueTiming.RealtimeWaitCycles = tc.cycles
			words := append([]uint32{realtime, 0}, tc.words...)
			h := newFetchHarness(t, spec, issueCode(append(words, mov)...), 1)
			h.runEventDriven(136)
			checkIssueDelta(t, h, 0, 8, 4)
			checkIssueDelta(t, h, 0, len(words)*4, tc.want)
		})
	}
}

func TestRealtimeCheckpoint(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming.RealtimeWaitCycles = 40
	const mov = uint32(0xbe8a000a)
	for _, tc := range []struct {
		wait uint32
		want uint64
	}{{partial, 40}, {drainLGKM, 44}} {
		code := issueCode(realtime, 0, realtime2, 0, tc.wait, mov, drainLGKM, mov)
		h := newFetchHarness(t, spec, code, 1)
		for h.cycle() < 80 && len(h.issueCycles(0, h.base)) == 0 {
			h.step()
		}
		h.checkpointAt = h.cycle() + 16
		h.retiredAt(160)
		checkIssueDelta(t, h, 0, 16, 8)
		checkIssueDelta(t, h, 0, 20, tc.want)
		checkIssueDelta(t, h, 0, 28, tc.want+8)
	}
}

func TestRealtimeWaitOtherWave(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming.RealtimeWaitCycles = 40
	h := newFetchHarness(t, spec, issueCode(realtime, 0, drainLGKM, encSCount), 2)
	h.waves[1].SetPC(h.base + 8)
	h.runEventDriven(160)
	checkIssueDelta(t, h, 0, 12, 40)
	first := h.issueCycles(0, h.base)
	other := h.issueCycles(1, h.base+12)
	if len(other) != 1 || other[0] >= first[0]+40 {
		t.Fatalf("unrelated wave blocked: clock %v, other %v", first, other)
	}
}

func TestRealtimeMixedWait(t *testing.T) {
	for _, memoryFirst := range []bool{true, false} {
		engine := newFakeEngine()
		c := newTestComputeUnit("CU", engine)
		c.comp.Spec.IssueTiming.RealtimeWaitCycles = 40
		w := newTestWave()
		startTestWave(c, w)
		i, err := gfx942Decoder().Decode(issueCode(realtime, 0))
		if err != nil {
			t.Fatal(err)
		}
		c.noteIssue(w, i)
		wait := testInst(testIDs.NewID(), insts.NewInst())
		wait.LKGMCNT = 1
		w.setTestInst(wait)
		startTestInst(c, wait.ID)
		w.execution().OutstandingScalarMemAccess = 1
		s := NewScheduler(c, nil, nil)
		engine.now = 12 * c.comp.Spec.Freq.Period()
		if _, done := s.evalSWaitCnt(w); done {
			t.Fatal("wait released with two outstanding accesses")
		}
		if memoryFirst {
			w.execution().OutstandingScalarMemAccess = 0
		} else {
			engine.now = 40 * c.comp.Spec.Freq.Period()
		}
		if _, done := s.evalSWaitCnt(w); !done {
			t.Fatalf("partial wait held with a single outstanding access, memoryFirst=%t", memoryFirst)
		}
	}
}

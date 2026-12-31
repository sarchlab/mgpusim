package cu

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

const (
	realtime  = uint32(0xc0940100) // s_memrealtime s[4:5], followed by a zero word
	drainLGKM = uint32(0xbf8cc07f) // s_waitcnt lgkmcnt(0)
)

func TestRealtimeWait(t *testing.T) {
	const (
		mov     = uint32(0xbe8a000a) // s_mov_b32 s10, s10
		partial = uint32(0xbf8cc17f) // s_waitcnt lgkmcnt(1)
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
	h := newFetchHarness(t, spec, issueCode(realtime, 0, mov, mov, mov, drainLGKM, mov), 1)
	for h.cycle() < 80 && len(h.issueCycles(0, h.base)) == 0 {
		h.step()
	}
	h.checkpointAt = h.cycle() + 8
	h.retiredAt(160)
	checkIssueDelta(t, h, 0, 20, 16)
	checkIssueDelta(t, h, 0, 24, 40)
}

func TestRealtimeDeadlineOverlap(t *testing.T) {
	engine := newFakeEngine()
	c := newTestComputeUnit("CU", engine)
	c.comp.Spec.IssueTiming.RealtimeWaitCycles = 40
	period := c.comp.Spec.Freq.Period()
	pool := NewWavefrontPool(c, 0, 2)
	for range 2 {
		testAddWave(pool, newTestWave())
	}
	w, other := c.wave(pool.ids()[0]), c.wave(pool.ids()[1])
	i, err := gfx942Decoder().Decode(issueCode(realtime, 0))
	if err != nil {
		t.Fatal(err)
	}
	c.noteIssue(w, i)
	wait := insts.NewInst()
	w.state().Issue.DSReady = 32 * period
	c.resumeAfterWait(w, wait)
	if w.state().Issue.Resume != 40*period {
		t.Fatal("earlier DS completion shortened the clock deadline")
	}
	w.state().Issue.DSReady = 44 * period
	c.resumeAfterWait(w, wait)
	if s := w.state().Issue; s.Resume != 44*period || s.PriorityUntil != 0 {
		t.Fatalf("overlapping LGKM deadlines: %+v", s)
	}
	c.resumeAfterWait(other, wait)
	if c.issueDelayed(other, wait) {
		t.Fatal("other wave inherited a wait")
	}
}

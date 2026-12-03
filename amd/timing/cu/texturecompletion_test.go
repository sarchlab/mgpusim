package cu

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestReadCompletionDepthPerSIMD16(t *testing.T) {
	f := newTextureFixture(t, 7)
	f.u.cu.comp.Spec.Texture.ReadNoticeAfterLastWrite = 4
	for _, tc := range []struct{ stride, depth int }{{0, 1}, {4, 1}, {8, 2}, {32, 8}, {128, 16}} {
		groups := f.u.plan(f.wave(20, ^uint64(0), 0, tc.stride))
		if !groups[0].FirstRead || groups[len(groups)-1].ReadDepth != tc.depth {
			t.Fatalf("stride %d: first=%v, depth=%d", tc.stride, groups[0].FirstRead, groups[len(groups)-1].ReadDepth)
		}
	}
	store := f.u.plan(f.wave(28, 1, 0, 0))
	if store[0].FirstRead || store[0].ReadDepth != 0 {
		t.Fatal("store published a read notification")
	}
	for _, records := range []int{0, 2} {
		fixture, w := indexedTextureWave(t, records)
		fixture.u.cu.comp.Spec.Texture.ReadNoticeAfterLastWrite = 4
		groups := fixture.u.plan(w)
		local := groups[len(groups)-1]
		if local.ZeroLanes == 0 || local.FirstRead || local.ReadDepth != 0 {
			t.Fatal("local BUFFER bounds writes participated in a read notice")
		}
		if records > 0 && (!groups[0].FirstRead || groups[len(groups)-2].ReadDepth == 0) {
			t.Fatal("mixed in/out-of-bounds load lost its read notice")
		}
	}
}

func TestSharedReadNotice(t *testing.T) {
	engine := newFakeEngine()
	c := newTestComputeUnit("CU", engine)
	spec := &c.comp.Spec.Texture
	spec.ReadNoticeAfterHandoff, spec.ReadNoticeAfterFirstWrite = 76, 24
	spec.ReadNoticeAfterLastWrite, spec.ExtraWordHalfCycles = 4, 3
	u := &textureUnit{cu: c}
	a, b := newTestWave(), newTestWave()
	startTestWave(c, a)
	startTestWave(c, b)
	period := c.comp.Spec.Freq.Period()
	engine.now = 100 * period
	u.state().FirstReadWrittenAt = 90 * period
	publish := func(batch textureBatch) {
		c.wave(batch.Wave).state().recordVMCompletion(u.readCompletionTime(batch), c.CurrentTime())
	}
	publish(textureBatch{Wave: a.handle, HandedOffAt: 60 * period, ReadDepth: 2})
	if a.state().vmCountReadyAt(0) != 136*period {
		t.Fatal("expected last TA handoff + 76 cycles")
	}
	engine.now = 101 * period
	u.state().FirstReadWrittenAt = 90 * period
	publish(textureBatch{Wave: a.handle, HandedOffAt: 50 * period, ReadDepth: 1})
	if a.state().vmCountReadyAt(0) != 136*period {
		t.Fatal("completion of a second load shortened its wave's pending wait")
	}
	engine.now = 130 * period
	u.state().FirstReadWrittenAt = engine.now
	publish(textureBatch{Wave: b.handle, HandedOffAt: 120 * period, ReadDepth: 4})
	if b.state().vmCountReadyAt(0) != 136*period {
		t.Fatal("second wave failed to share pending notification")
	}
	// With no notice pending, first write and lane position depth can each
	// independently determine the deadline.
	engine.now = 200 * period
	u.state().FirstReadWrittenAt = 192 * period
	publish(textureBatch{Wave: b.handle, HandedOffAt: 100 * period, ReadDepth: 3})
	if b.state().vmCountReadyAt(0) != 216*period {
		t.Fatal("expected first batch write + 24 cycles")
	}
	engine.now = 250 * period
	publish(textureBatch{Wave: a.handle, HandedOffAt: 160 * period, ReadDepth: 4})
	if a.state().vmCountReadyAt(0) != 258*period {
		t.Fatal("expected last write + 4 + floor(3 × 1.5) cycles")
	}
}

func TestWaitForReadNotice(t *testing.T) {
	engine := newFakeEngine()
	c := newTestComputeUnit("CU", engine)
	a := newTestWave()
	startTestWave(c, a)
	period := c.comp.Spec.Freq.Period()
	a.state().recordVMCompletion(258*period, engine.now)
	s := NewScheduler(c, nil, nil)
	i := testInst(testIDs.NewID(), insts.NewInst())
	a.setTestInst(i)
	startTestInst(c, i.ID)
	events := len(engine.scheduled)
	if progress, _ := s.evalSWaitCnt(a); progress {
		t.Fatal("zero-count wait released before the notice")
	}
	if len(engine.scheduled) != events+1 {
		t.Fatal("zero-count wait did not schedule a wakeup")
	}
	wakeup := engine.scheduled[events]
	if wakeup.HandlerID() != c.comp.Name() || wakeup.Time() != 258*period {
		t.Fatalf("unexpected read-notice wakeup: %s at %d", wakeup.HandlerID(), wakeup.Time())
	}
	a.Inst().VMCNT = 1
	if progress, _ := s.evalSWaitCnt(a); !progress {
		t.Fatal("nonzero-count wait stalled for read visibility")
	}
	// One younger memory operation is still in TD. Releasing vmcnt(1)
	// now requires the older read's notification.
	a.execution().OutstandingVectorMemAccess = 1
	if progress, _ := s.evalSWaitCnt(a); progress {
		t.Fatal("partial wait released before the older read notification")
	}
	a.execution().OutstandingVectorMemAccess = 0
	a.Inst().VMCNT = 0
	engine.now = 258 * period
	if progress, _ := s.evalSWaitCnt(a); !progress {
		t.Fatal("zero-count wait failed to release at the deadline")
	}
}

func TestReadNoticeCheckpoint(t *testing.T) {
	spec := DefaultSpec()
	spec.Texture = TextureSpec{TALatency: 1, TDLatency: 1, BatchWidth: 4, WritebackWidth: 16, ReadNoticeAfterHandoff: 76}
	f := configuredTextureFixture(t, spec, false)
	w := f.wave(20, 1, 0, 0)
	f.u.AcceptWave(w)
	f.u.Run()
	f.at(1)
	f.u.Run()
	f.p.Deliver(f.reply(f.p.sent[0]))
	f.at(2)
	f.u.Run()
	f.at(3)
	f.u.Run()
	period := f.u.cu.comp.Spec.Freq.Period()
	var snapshot bytes.Buffer
	if err := f.u.cu.comp.SaveCheckpoint(&snapshot); err != nil {
		t.Fatal(err)
	}
	restored := configuredTextureFixture(t, spec, false)
	if err := restored.u.cu.comp.LoadCheckpoint(&snapshot); err != nil {
		t.Fatal(err)
	}
	want := 76 * period
	if restored.u.cu.wave(w.handle).state().vmCountReadyAt(0) != want || restored.u.state().ReadNoticeAt != want {
		t.Fatal("checkpoint lost wave or CU read visibility deadline")
	}
}

func TestPartialWaitUsesOnlyRequiredCompletions(t *testing.T) {
	w := &WaveState{}
	w.recordVMCompletion(20, 10)
	w.recordVMCompletion(40, 12)
	w.recordVMCompletion(0, 14) // a younger store shares the prior deadline
	w.Execution.OutstandingVectorMemAccess = 1
	for threshold, want := range map[int]timing.VTimeInPicoSec{1: 40, 2: 40, 3: 20, 4: 0} {
		if got := w.vmCountReadyAt(threshold); got != want {
			t.Fatalf("vmcnt(%d) ready at %d, want %d", threshold, got, want)
		}
	}
	w.recordVMCompletion(50, 45)
	if len(w.VMCompletionTimes) != 1 || w.vmCountReadyAt(1) != 50 {
		t.Fatal("expired counter completions were retained")
	}
}

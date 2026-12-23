package cu

import (
	"bytes"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

func globalSourceFixture(t *testing.T, latency int, enabled bool) *textureFixture {
	t.Helper()
	spec := DefaultSpec()
	spec.IsCDNA3 = true
	spec.Log2VectorCachelineSize = 7
	spec.Texture = TextureSpec{
		TALatency: latency, TDLatency: 1, BatchWidth: 4, WritebackWidth: 16,
		WideQuads: true, HoldGlobalBase: enabled,
	}
	return configuredTextureFixture(t, spec, false)
}

func startGlobalSource(t *testing.T, f *textureFixture, op, base byte, mask uint64) *Wavefront {
	t.Helper()
	c := f.u.cu
	w := checkpointGroup(c).waves()[0]
	w.setTestInst(lifecycleInstruction(t, c, []byte{0, 0x80, op << 2, 0xdc, 1, 4, base, 4}))
	w.execution().State = wavefront.WfRunning
	w.SetEXEC(mask)
	c.beginInstruction(w, w.InstID())
	for lane := range 64 {
		w.emulation().WriteOperand(w.Inst().Addr, lane, uint64(lane*16))
	}
	f.u.AcceptWave(w)
	return w
}

func scalarWriter(first, n int) *insts.Inst {
	i := insts.NewInst()
	i.FormatType = insts.SOP2
	i.Dst = insts.NewSRegOperand(first, first, n)
	return i
}

func TestGlobalSourceLivesUntilLastTAInput(t *testing.T) {
	for _, op := range []byte{21, 23, 31} {
		f := globalSourceFixture(t, 25, true)
		w := startGlobalSource(t, f, op, 20, ^uint64(0))
		other := checkpointGroup(f.u.cu).waves()[0]
		for cycle := range 16 {
			f.at(cycle)
			f.u.Run()
			want := cycle < 15
			if f.u.CanAcceptWave() == want {
				t.Fatalf("op %d cycle %d: unexpected TA input availability", op, cycle)
			}
			for _, dst := range []struct {
				reg, n  int
				overlap bool
			}{{19, 1, false}, {18, 4, true}, {20, 1, true}, {21, 1, true}, {22, 1, false}} {
				i := scalarWriter(dst.reg, dst.n)
				if f.u.cu.issueDelayed(w, i) != (want && dst.overlap) || f.u.cu.issueDelayed(other, i) {
					t.Fatalf("op %d cycle %d destination %+v", op, cycle, dst)
				}
			}
		}
		if f.u.state().TA.Size() != 16 || len(f.p.sent) != 0 {
			t.Fatal("must release before the ROB handoff")
		}
	}
}

func TestGlobalSourceOnlyForActiveScalarAddress(t *testing.T) {
	for _, tc := range []struct {
		base          byte
		mask          uint64
		enabled, want bool
	}{
		{0, 255, true, true},    // Two quads using s[0:1].
		{0, 255, false, false},  // Timing disabled.
		{127, 255, true, false}, // OFF.
		{0, 0, true, false},     // No active lanes.
		{0, 15, true, false},    // Only one quad, already admitted.
	} {
		f := globalSourceFixture(t, 25, tc.enabled)
		w := startGlobalSource(t, f, 23, tc.base, tc.mask)
		f.at(0)
		f.u.Run()
		if f.u.cu.issueDelayed(w, scalarWriter(0, 1)) != tc.want {
			t.Fatalf("unexpected stall: %+v", tc)
		}
	}
}

func TestGlobalSourceLetsIndependentWaveIssue(t *testing.T) {
	f := globalSourceFixture(t, 25, true)
	c := f.u.cu
	w := startGlobalSource(t, f, 31, 20, 255)
	other := checkpointGroup(c).waves()[0]
	other.execution().State = wavefront.WfReady
	for _, wave := range []*Wavefront{w, other} {
		// s_add_u32 s20, s20, 0x400
		wave.setTestNextInst(lifecycleInstruction(t, c, []byte{20, 255, 20, 128, 0, 4, 0, 0}))
		c.WfPools[0].AddWf(wave)
	}
	arbiter := NewIssueArbiter(c)
	for cycle, want := range []*Wavefront{other, w} {
		f.at(cycle)
		f.u.Run()
		got := arbiter.Arbitrate(c.WfPools)
		if len(got) != 1 || got[0].handle != want.handle {
			t.Fatalf("cycle %d: expected wave %d to win scalar issue", cycle, want.handle)
		}
	}
}

func TestGlobalSourceSurvivesInputBackpressureAndRestore(t *testing.T) {
	f := globalSourceFixture(t, 1, true)
	w := startGlobalSource(t, f, 23, 20, 255)
	f.p.full = true
	for cycle := range 6 {
		f.at(cycle)
		f.u.Run()
	}
	if len(f.u.state().Pending) != 1 || !f.u.cu.issueDelayed(w, scalarWriter(21, 1)) {
		t.Fatal("blocked input released a live address")
	}
	var archive bytes.Buffer
	if err := f.u.cu.comp.SaveCheckpoint(&archive); err != nil {
		t.Fatal(err)
	}
	next := globalSourceFixture(t, 1, true)
	if err := next.u.cu.comp.LoadCheckpoint(&archive); err != nil {
		t.Fatal(err)
	}
	next.u.state().TA.BindClock(next.clock)
	next.u.state().TD.BindClock(next.clock)
	restored := next.u.cu.wave(w.handle)
	if !next.u.cu.issueDelayed(restored, scalarWriter(21, 1)) {
		t.Fatal("checkpoint lost the active address")
	}
	next.at(6)
	next.u.Run()
	if next.u.cu.issueDelayed(restored, scalarWriter(21, 1)) || !next.u.CanAcceptWave() {
		t.Fatal("last batch did not release its source")
	}
}

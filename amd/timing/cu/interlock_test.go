package cu

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

// gfx942 instructions used by the issue tests.
const (
	cmpMask    = uint32(0x7d8200c1) // v_cmp_lt_i32 vcc, -1, v0
	firstLane  = uint32(0x7e100505) // v_readfirstlane_b32 s8, v5
	branchMask = uint32(0xbf860001) // s_cbranch_vccz +1
	branchExec = uint32(0xbf880001) // s_cbranch_execz +1
	setExec    = uint32(0xbefe01c1) // s_mov_b64 exec, -1
	shiftK     = uint32(0x24140082) // v_lshlrev_b32 v10, 2, v0
	broadcast  = uint32(0x7e06020c) // v_mov_b32 v3, s12
	rcpIFlag   = uint32(0x7e1c470e) // v_rcp_iflag_f32 v14, v14
	rcpF64     = uint32(0x7e1c4b0e) // v_rcp_f64 v[14:15], v[14:15]
)

func issueCode(words ...uint32) []byte {
	var code []byte
	for _, w := range words {
		code = binary.LittleEndian.AppendUint32(code, w)
	}
	return binary.LittleEndian.AppendUint32(code, encEndPgm[0])
}

func TestScalarResultIssue(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming = IssueTimingSpec{ScalarResultCycles: 20, MaskBranchCycles: 24, ExecBranchCycles: 8}
	for _, tc := range []struct {
		name  string
		words []uint32
		delta uint64
	}{
		{"compare to unrelated SALU", []uint32{cmpMask, encSCount}, 20},
		{"readfirstlane to unrelated SALU", []uint32{firstLane, encSCount}, 20},
		{"readfirstlane to dependent SALU", []uint32{firstLane, 0x800c8108}, 20},
		{"independent VALU", []uint32{cmpMask, encVAddU32[0]}, 4},
		{"intervening vector issues", []uint32{cmpMask, encVAddU32[0], encVAddU32[0], encSCount}, 20},
		{"explicit scalar pair", []uint32{0xd0c10008, 0x000200c1, branchMask}, 24},
		{"implicit mask", []uint32{cmpMask, branchMask}, 24},
		{"EXEC write", []uint32{setExec, branchExec}, 8},
		{"ordinary SGPR write", []uint32{encSCount, branchExec}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFetchHarness(t, spec, issueCode(tc.words...), 1)
			h.runEventDriven(120)
			checkIssueDelta(t, h, 0, 4*(len(tc.words)-1), tc.delta)
		})
	}
}

func checkIssueDelta(t *testing.T, h *fetchHarness, from, to int, want uint64) {
	t.Helper()
	a, b := h.issueCycles(0, h.base+uint64(from)), h.issueCycles(0, h.base+uint64(to))
	if len(a) != 1 || len(b) != 1 || b[0]-a[0] != want {
		t.Fatalf("issue at %d and %d: got %v and %v, want %d cycles apart", from, to, a, b, want)
	}
}

func TestMaskBranchFallthroughAndRedirect(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming.MaskFallthroughCycles = 28
	// Fallthrough can use the rest of the block, even after a checkpoint.
	code := append(sNopBytes(20), issueCode(branchExec, encSCount, encSCount, encSCount)...)
	h := newFetchHarness(t, spec, code, 1)
	h.checkpointAt = 46
	h.retiredAt(200)
	checkIssueDelta(t, h, 20, 24, 4)
	checkIssueDelta(t, h, 20, 32, 28)
	// EXEC is nonzero so EXECNZ takes its branch over the last dword.
	code = append(sNopBytes(24), issueCode(0xbf890001, encSCount, encSCount)...)
	h = newFetchHarness(t, spec, code, 1)
	h.retiredAt(200)
	checkIssueDelta(t, h, 24, 32, 20)
}

func TestIssueDeadlineCheckpoint(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming.ScalarResultCycles = 28
	h := newFetchHarness(t, spec, issueCode(firstLane, encSCount), 1)
	h.checkpointAt = 30
	h.retiredAt(200)
	checkIssueDelta(t, h, 0, 4, 28)
}

func TestAsymmetricVALUSlots(t *testing.T) {
	decode := func(word uint32) *insts.Inst {
		i, err := gfx942Decoder().Decode(issueCode(word))
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	for _, tc := range []struct {
		first, second uint32
		canPair       bool
	}{
		{shiftK, encVAddU32K[0], true},
		{encVAddU32K[0], shiftK, false},
		{firstLane, broadcast, true},
		{broadcast, firstLane, false},
		{broadcast, cmpMask, true},
		{encVAddU32[0], cmpMask, false},
		{shiftK, shiftK, false},
	} {
		var turn valuTurn
		if !turn.take(decode(tc.first), true) || turn.take(decode(tc.second), true) != tc.canPair {
			t.Fatalf("unexpected outcome for %08x followed by %08x", tc.first, tc.second)
		}
		if !tc.canPair && !turn.take(decode(encVAddU32[0]), true) {
			t.Fatal("rejecting a candidate consumed the second slot")
		}
		if turn.take(decode(encVAddU32[0]), true) {
			t.Fatal("accepted a third VALU")
		}
	}
}

func TestWaitResumeOrder(t *testing.T) {
	engine := newFakeEngine()
	c := newTestComputeUnit("CU", engine)
	c.comp.Spec.IssueTiming = IssueTimingSpec{ReadResumeCycles: 8, VectorResumePriorityCycles: 64}
	pool := NewWavefrontPool(c, 0, 4)
	for range 4 {
		testAddWave(pool, newTestWave())
	}
	ids := slices.Clone(pool.ids())
	period := c.comp.Spec.Freq.Period()
	a := NewIssueArbiter(c)
	for _, index := range []int{1, 3} {
		w := c.wave(ids[index])
		w.state().Issue.VectorReady = 8 * period
		c.resumeAfterWait(w, insts.NewInst())
		if !c.issueDelayed(w, insts.NewInst()) {
			t.Fatal("resumed too early")
		}
	}
	engine.now = 8 * period
	if c.issueDelayed(c.wave(ids[1]), insts.NewInst()) {
		t.Fatal("resumed too late")
	}
	if !slices.Equal(a.issueOrder(pool), []waveHandle{ids[1], ids[3], ids[0], ids[2]}) {
		t.Fatal("unstable wake priority")
	}
	engine.now = 72 * period
	if !slices.Equal(pool.ids(), ids) || !slices.Equal(a.issueOrder(pool), ids) {
		t.Fatal("changed pool or leaked priority")
	}
}

func TestWaitInterlockStartsAtRelease(t *testing.T) {
	engine := newFakeEngine()
	c := newTestComputeUnit("CU", engine)
	c.comp.Spec.IssueTiming = IssueTimingSpec{ReadResumeCycles: 8, VectorResumePriorityCycles: 64}
	w := newTestWave()
	startTestWave(c, w)
	period := c.comp.Spec.Freq.Period()
	s := NewScheduler(c, nil, nil)
	i := testInst(testIDs.NewID(), insts.NewInst())
	w.setTestInst(i)
	startTestInst(c, i.ID)
	w.execution().OutstandingVectorMemAccess = 1
	if progress, _ := s.evalSWaitCnt(w); progress {
		t.Fatal("released an outstanding read")
	}
	w.execution().OutstandingVectorMemAccess = 0
	c.comp.Spec.Texture.ReadNoticeAfterHandoff = 20
	u := &textureUnit{cu: c}
	u.publishReadCompletion(textureBatch{Wave: w.handle, ReadDepth: 1})
	if progress, _ := s.evalSWaitCnt(w); progress {
		t.Fatal("released before read notice")
	}
	engine.now = 20 * period
	if _, ok := s.evalSWaitCnt(w); !ok {
		t.Fatal("did not release at read notice")
	}
	if st := w.state().Issue; st.Resume != 28*period || st.PriorityUntil != 92*period {
		t.Fatalf("unexpected wait state %+v", st)
	}
	engine.now = 100 * period
	if _, ok := s.evalSWaitCnt(w); !ok || c.issueDelayed(w, insts.NewInst()) {
		t.Fatal("unstalled wait added latency")
	}
}

func TestInvalidIssueTiming(t *testing.T) {
	for _, bad := range []IssueTimingSpec{
		{ReciprocalIssueCycles: -1}, {RealtimeWaitCycles: -1},
		{ScalarResultCycles: -1}, {MaskBranchCycles: -1}, {ExecBranchCycles: -1},
		{ReadResumeCycles: -1}, {VectorResumePriorityCycles: -1},
		{VectorResumePriorityCycles: 64}, {MaskFallthroughCycles: 4}, {AsymmetricVALU: true},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("accepted invalid timing %+v", bad)
				}
			}()
			spec := DefaultSpec()
			spec.IssueTiming = bad
			builder := MakeBuilder().WithSpec(spec)
			builder.mustHaveValidSpec()
		}()
	}
}

func TestReciprocalIssue(t *testing.T) {
	const (
		sMov   = uint32(0xbe8a000a) // s_mov_b32 s10, s10
		vMov   = uint32(0x7e16030b) // v_mov_b32 v11, v11
		cvtF32 = uint32(0x7e220d0f) // v_cvt_f32_u32 v17, v15
		cvtF64 = uint32(0x7e202c02) // v_cvt_f64_u32 v[16:17], s2
		rcpF32 = uint32(0x7e1c450e) // v_rcp_f32 v14, v14
		bfeU32 = uint32(0x92840201) // s_bfe_u32 s4, s1, s2 (SOP2 opcode 37)
	)
	for _, tc := range []struct {
		name   string
		words  []uint32
		cycles int
		want   uint64
	}{
		{"independent f32 conversion", []uint32{rcpIFlag, cvtF32}, 16, 16},
		{"independent f64 conversion", []uint32{rcpF64, cvtF64}, 16, 16},
		{"other VALU", []uint32{rcpF64, shiftK}, 16, 16},
		{"scalar move", []uint32{rcpF64, sMov}, 16, 16},
		{"vector move", []uint32{rcpIFlag, vMov}, 16, 16},
		{"scalar then vector", []uint32{rcpF64, sMov, vMov}, 16, 20},
		{"scalar then conversion", []uint32{rcpIFlag, sMov, cvtF32}, 16, 20},
		{"scalar add", []uint32{rcpIFlag, encSCount}, 16, 16},
		{"scalar nop", []uint32{rcpF64, encSNop[0]}, 16, 16},
		{"ordinary move", []uint32{vMov, sMov}, 16, 4},
		{"ordinary reciprocal", []uint32{rcpF32, cvtF32}, 16, 4},
		{"same opcode in SOP2", []uint32{bfeU32, cvtF32}, 16, 4},
		{"disabled", []uint32{rcpF64, cvtF64}, 0, 4},
		{"configured", []uint32{rcpIFlag, cvtF32}, 12, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := mi300xFetchSpec()
			spec.IssueTiming.ReciprocalIssueCycles = tc.cycles
			h := newFetchHarness(t, spec, issueCode(tc.words...), 1)
			h.runEventDriven(120)
			checkIssueDelta(t, h, 0, 4*(len(tc.words)-1), tc.want)
		})
	}
}

func TestReciprocalDeadlineCheckpoint(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming.ReciprocalIssueCycles = 16
	const branch = uint32(0xbf820001) // s_branch 1 skips the NOP
	h := newFetchHarness(t, spec, issueCode(rcpF64, branch, encSNop[0], shiftK), 1)
	for h.cycle() < 80 && len(h.issueCycles(0, h.base)) == 0 {
		h.step()
	}
	if got := h.waves[0].scoreboard().VGPRBusyUntil[14]; got != 4 {
		t.Fatalf("reciprocal register busy for %d cycles, want 4", got)
	}
	h.checkpointAt = h.cycle() + 8
	h.retiredAt(120)
	checkIssueDelta(t, h, 0, 4, 16)
	if len(h.issueCycles(0, h.base+8)) != 0 || len(h.issueCycles(0, h.base+12)) != 1 {
		t.Fatal("expected the branch to skip the NOP and issue its target once")
	}
}

func TestScalarToVMemIssue(t *testing.T) {
	const (
		mov = uint32(0xbe9f001e) // s_mov_b32 s31, s30
		nop = uint32(0xbf800000) // s_nop 0
	)
	spec := mi300xFetchSpec()
	spec.IssueTiming.ScalarToVMemCycles = 8
	for _, tc := range []struct {
		name   string
		a, b   uint32
		cycles uint64
	}{
		{"mov then nop", mov, nop, 8},
		{"nop then mov", nop, mov, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// global_load_dwordx4 v[4:7], v1, s[20:21] sc1
			h := newFetchHarness(t, spec, issueCode(tc.a, tc.b, 0xde5c8000, 0x04140001), 1)
			h.waves[0].SetEXEC(0)
			h.runEventDriven(100)
			checkIssueDelta(t, h, 0, 8, tc.cycles)
		})
	}
}

func TestScalarToVMemCheckpoint(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming.ScalarToVMemCycles = 8
	// s_mov_b32 s31, s30 and global_store_dwordx4 v1, v[4:7], s[20:21]
	code := issueCode(0xbe9f001e, 0xdc7c8000, 0x00140401)
	h := newFetchHarness(t, spec, code, 1)
	h.waves[0].SetEXEC(0)
	for h.cycle() < 80 && len(h.issueCycles(0, h.base)) == 0 {
		h.step()
	}
	h.checkpointAt = h.cycle() + 2
	h.retiredAt(120)
	checkIssueDelta(t, h, 0, 4, 8)
}

package cu

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestIssueMatchesPipeline(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming = IssueTimingSpec{ScalarResultCycles: 20, MaskBranchCycles: 24, ExecBranchCycles: 8,
		MaskFallthroughCycles: 20, AsymmetricVALU: true, ReadResumeCycles: 12, VectorResumePriorityCycles: 64}
	const barrier = 0xbf8a0000
	for _, tc := range []struct {
		name  string
		spec  Spec
		code  []byte
		waves int
	}{
		{"scalar and mask interlocks", spec, issueCode(cmpMask, branchMask, firstLane, encSCount, setExec, branchExec), 4},
		{"asymmetric and barrier", spec, issueCode(broadcast, cmpMask, shiftK, barrier, encVAddU32[0], barrier), 12},
		{"dependent vector loop body", spec, straightLine(encVAddF32, 128), 8},
		{"legacy LDS", DefaultSpec(), issueCode(0xd81a0000, 0x100, barrier, 0xd86c0000, 0x02000000), 8},
		{"legacy contention", DefaultSpec(), issueCode(encSAdd[0], barrier, encVMov[0], encSAdd[0], sBranch, encVMov[0]), 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reference := newFetchHarnessIn(t, true, tc.spec, tc.code, tc.waves)
			tc.spec.ExecutionModel = "issue"
			candidate := newFetchHarnessIn(t, true, tc.spec, tc.code, tc.waves)
			if candidate.cu.issue == nil || len(candidate.cu.comp.State.Decoders) != 0 || candidate.cu.BranchUnit != nil {
				t.Fatal("issue model must run without pipeline stages")
			}
			reference.wg.state().LDS = make([]byte, 64)
			candidate.wg.state().LDS = make([]byte, 64)
			candidate.checkpointAt = 23
			want := reference.retiredAt(20000)
			got := candidate.retiredAt(20000)
			if got != want || !reflect.DeepEqual(reference.issues, candidate.issues) ||
				!slices.Equal(reference.sentAt, candidate.sentAt) {
				t.Fatalf("retirement %d vs %d, first wave %v vs %v", got, want, candidate.issues[0], reference.issues[0])
			}
			assertLifecycleHolders(t, candidate.cu)
		})
	}
}

func TestIssueMatrixAndMemory(t *testing.T) {
	spec := matrixIssueSpec()
	spec.IssueTiming.ReadResumeCycles = 12
	const waitAll = 0xbf8c0000
	for name, code := range map[string][]byte{
		"independent and dependent": program(mfma16x16x4F32(0, 8, 9, false), vMovB32(10, 8), vMovB32(11, 0), sEndPgm),
		"matrix to LDS":             program(mfma16x16x4F32(4, 8, 9, false), dsWrite2B32(0, 1, 4), issueCode(waitAll)),
		"matrix to VMEM": program(mfma16x16x4F32(4, 8, 9, false), globalStoreDword(0, 4, 0),
			globalLoadDword(5, 0, 0), issueCode(waitAll)),
	} {
		t.Run(name, func(t *testing.T) {
			simds := []int{0, 1}
			want := runMatrixProgramWith(t, spec, code, simds, 0, -1)
			issue := spec
			issue.ExecutionModel = "issue"
			got := runMatrixProgramWith(t, issue, code, simds, 0, 5)
			if !reflect.DeepEqual(want, got) {
				t.Fatalf("pipeline %+v, issue %+v", want, got)
			}
		})
	}
}

func TestIssueSMEMBackpressure(t *testing.T) {
	spec := DefaultSpec()
	spec.ExecutionModel = "issue"
	// All four wavefronts load s0 and wait for lgkmcnt(0).
	h := newFetchHarness(t, spec, issueCode(0xc0000000, 0, 0xbf8c0000), 4)
	scalar := newFakePort("CU.ScalarMem")
	scalar.full = true
	h.cu.ToScalarMem = scalar
	h.cu.issue.scalar.readBufSize = 1
	for range 48 {
		h.step()
	}
	if len(h.cu.comp.State.ScalarUnit.Reads) != 1 || len(scalar.sent) != 0 ||
		len(h.cu.comp.State.Issue.Scalar.Active) != 2 {
		t.Fatal("scalar queue did not exert backpressure")
	}
	replaceCUState(t, h.cu)
	h.cu.comp.State.AfterCheckpointLoad(h.cu.comp)
	scalar.full = false
	replied := 0
	for range 100 {
		h.step()
		replied = replyVectorMemory(scalar, replied)
		if h.retired() {
			break
		}
	}
	if !h.retired() || replied != 4 || len(h.cu.comp.State.Scalar) != 0 {
		t.Fatalf("retired %v, requests %d", h.retired(), replied)
	}
}

func TestIssueUsesAbsoluteRegisterCycles(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.ExecutionModel = "issue"
	h := newFetchHarness(t, spec, straightLine(encVAddF32, 2), 1)
	for range 50 {
		h.step()
		if len(h.issues[0]) != 0 {
			break
		}
	}
	w := h.waves[0]
	if len(h.issues[0]) != 1 {
		t.Fatal("missing first issue")
	}
	sb := w.scoreboard()
	ready := int(h.cycle()) + 4
	if sb.VGPRBusyUntil[2] != ready {
		t.Fatalf("ready cycle %d, want %d", sb.VGPRBusyUntil[2], ready)
	}
	h.step()
	inst := w.Inst()
	if inst.ExeUnit != insts.ExeUnitVALU || sb.VGPRBusyUntil[2] != ready ||
		!sb.hasHazardAt(inst, ready-1) || sb.hasHazardAt(inst, ready) {
		t.Fatal("incorrect ready boundary")
	}
}

func TestIssueModelRejectsUnknownName(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("invalid execution model accepted")
		}
	}()
	spec := DefaultSpec()
	spec.ExecutionModel = "invalid"
	checkpointCU(t, spec)
}

func TestIssueIdleResume(t *testing.T) {
	spec := mi300xFetchSpec()
	spec.IssueTiming = IssueTimingSpec{ScalarResultCycles: 20, MaskBranchCycles: 24, ExecBranchCycles: 8}
	code := issueCode(cmpMask, branchMask, firstLane, encSCount, setExec, branchExec)
	ref := newFetchHarness(t, spec, code, 4)
	ref.runEventDriven(500)
	spec.ExecutionModel = "issue"
	h := newFetchHarness(t, spec, code, 4)
	h.runEventDriven(500)
	if !h.retired() || !reflect.DeepEqual(ref.issues, h.issues) {
		t.Fatalf("lost wakeup or different issue turns, got %v, want %v", h.issues, ref.issues)
	}
}

// A taken backward branch can amplify a one-cycle disagreement every loop.
// Match every dynamic issue including multiple redirects across fetch blocks.
func TestIssueRepeatedRedirects(t *testing.T) {
	spec := mi300xFetchSpec()
	code, _ := (loopKernel{offset: 20, body: "vVSCB"}).code(0)
	ref := newFetchHarness(t, spec, code, 1)
	spec.ExecutionModel = "issue"
	h := newFetchHarness(t, spec, code, 1)
	h.checkpointAt = 67
	for range 5000 {
		ref.step()
		h.step()
	}
	if len(ref.issues[0]) < 200 || !slices.Equal(h.issues[0], ref.issues[0]) ||
		!slices.Equal(h.sentAt, ref.sentAt) {
		t.Fatal("repeated branch issue or fetch cycles drifted")
	}
}

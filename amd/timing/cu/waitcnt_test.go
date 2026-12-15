package cu

import (
	"encoding/binary"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestCDNA3WaitCountsPendingVectorInstructions(t *testing.T) {
	c := newTestComputeUnit("CU", newFakeEngine())
	decoder := insts.NewDisassembler()
	decoder.IsCDNA3 = true
	c.Decoder = decoder
	w := newTestWave()
	startTestWave(c, w)
	s := NewScheduler(c, nil, nil)
	id := testIDs.NewID()
	c.rememberInstruction(w.handle, InstructionState{ID: id, Raw: binary.LittleEndian.AppendUint32(nil, 0xbf8c8f71)})
	w.SetInstID(id)
	startTestInst(c, id)
	w.execution().OutstandingVectorMemAccess = 34
	if _, done := s.evalSWaitCnt(w); done {
		t.Fatal("vmcnt(33) allowed 34 outstanding operations")
	}
	w.execution().OutstandingVectorMemAccess = 33
	if _, done := s.evalSWaitCnt(w); !done {
		t.Fatal("vmcnt(33) blocked at 33 outstanding operations")
	}
}

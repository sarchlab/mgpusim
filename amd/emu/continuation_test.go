package emu

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// A consumer waits on another workgroup. Its second wave reaches the
// barrier immediately. Only the first wave may poll after resumption.
type pollProgram struct {
	mockBenchALU
	ready                    bool
	polls, started, finished int
}

func (m *pollProgram) Read(_ vm.PID, pc, _ uint64) []byte { return []byte{byte((pc - 0x1000) / 4)} }
func (m *pollProgram) Write(vm.PID, uint64, []byte)       {}
func (m *pollProgram) Decode(buf []byte) (*insts.Inst, error) {
	i := insts.NewInst()
	i.ByteSize = 4
	i.FormatType = insts.SOPP
	switch buf[0] {
	case 2:
		i.Opcode = 10 // barrier
	case 4:
		i.Opcode = 1 // end
	default:
		i.Opcode = 0
	}
	return i, nil
}

func (m *pollProgram) Run(s InstEmuState) {
	w := s.(*Wavefront)
	if w.WG.IDX == 1 {
		m.ready = true
		w.SetPC(0x1010)
		return
	}
	switch w.PC() {
	case 0x1004:
		m.started++
		w.SetEXEC(7)
		w.SetSCC(1)
		w.SetFP16OverflowClamp(true)
		w.SetVCC(5)
		w.M0 = 42
		w.SRegFile[17] = 13
		w.VRegFile[128] = 24
		if w.FirstWiFlatID != 0 {
			w.LDS[0] = 17
			w.SetPC(0x1008)
		}
	case 0x1008:
		m.polls++
		if !m.ready {
			w.SetPC(0x1004)
		}
	case 0x1010:
		if !m.ready || !w.FP16OverflowClamp() || w.EXEC() != 7 || w.SCC() != 1 || w.VCC() != 5 || w.M0 != 42 ||
			w.SRegFile[17] != 13 || w.VRegFile[128] != 24 || w.LDS[0] != 17 || w.PID() != 3 {
			panic("lost emulation state across barrier")
		}
		m.finished++
	}
}

func pollCU(t *testing.T, program *pollProgram) (*sim.Simulation, *Comp) {
	t.Helper()
	s := sim.MakeBuilder().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	resources := Resources{Decoder: program, StorageAccessor: program, ALU: program}
	cu := MakeBuilder().WithSimulation(s).WithResources(resources).Build("CU")
	cu.BindPort(DispatchPortName, twowaybuffered.MakeBuilder().WithSimulation(s).Build())
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	return s, cu
}

func pollRequest(s *sim.Simulation, index int) messaging.Msg {
	wg := exampleWorkGroup(s)
	wg.IDX = index
	wg.Packet.GroupSegmentSize = 16
	if index == 0 {
		second := *wg.Wavefronts[0]
		second.UID = s.NewID()
		second.FirstWiFlatID = 64
		wg.Wavefronts = append(wg.Wavefronts, &second)
	}
	return messaging.Msg{ID: s.NewID(), Payload: protocol.MapWGReq{WorkGroup: kernels.WorkGroupSnapshot(wg), PID: 3}}
}

func TestPollAcrossCheckpoint(t *testing.T) {
	program := &pollProgram{}
	s, cu := pollCU(t, program)
	consumer, producer := pollRequest(s, 0), pollRequest(s, 1)
	cu.State.QueuedWGs = []messaging.Msg{consumer, producer}
	cu.Middlewares.Processor.runEmulation(cu, 0)
	if !program.ready || program.polls != instructionsPerSlice-1 || program.started != 2 || program.finished != 0 {
		t.Fatalf("first pass %+v", program)
	}
	if len(cu.State.Suspended) != 1 || len(cu.State.PendingCompletions) != 1 ||
		cu.State.PendingCompletions[0].ReqID != producer.ID {
		t.Fatal("expected only producer completion")
	}
	if !cu.State.Suspended[0].Waves[1].AtBarrier {
		t.Fatal("peer not waiting")
	}
	var archive bytes.Buffer
	if err := cu.SaveCheckpoint(&archive); err != nil {
		t.Fatal(err)
	}
	restored := &pollProgram{ready: true}
	_, next := pollCU(t, restored)
	if err := next.LoadCheckpoint(&archive); err != nil {
		t.Fatal(err)
	}
	if next.Middlewares.Processor.runEmulation(next, 1) {
		t.Fatal("resumed before next pass")
	}
	next.Middlewares.Processor.runEmulation(next, next.State.NextEmulationAt)
	if restored.started != 0 || restored.polls != 1 || restored.finished != 2 {
		t.Fatalf("resumed %+v", restored)
	}
	if len(next.State.Suspended) != 0 || len(next.State.PendingCompletions) != 2 ||
		next.State.PendingCompletions[1].ReqID != consumer.ID {
		t.Fatal("consumer completion lost or duplicated")
	}
}

// Every consumer has two waves. No queued descriptor should acquire
// register storage until it can be admitted as a whole group.
func TestBoundedResidentWaves(t *testing.T) {
	program := &pollProgram{}
	s, cu := pollCU(t, program)
	for range maxResidentWaves/2 + 1 {
		cu.State.QueuedWGs = append(cu.State.QueuedWGs, pollRequest(s, 0))
	}
	lastID := cu.State.QueuedWGs[len(cu.State.QueuedWGs)-1].ID
	cu.Middlewares.Processor.runEmulation(cu, 0)
	if len(cu.State.Suspended) != maxResidentWaves/2 || len(cu.State.QueuedWGs) != 1 ||
		cu.State.QueuedWGs[0].ID != lastID || program.started != maxResidentWaves {
		t.Fatal("expected final group to remain queued")
	}
	program.ready = true
	cu.Middlewares.Processor.runEmulation(cu, cu.State.NextEmulationAt)
	if len(cu.State.Suspended) != 0 || len(cu.State.QueuedWGs) != 0 || program.finished != maxResidentWaves+2 {
		t.Fatal("groups did not drain")
	}
}

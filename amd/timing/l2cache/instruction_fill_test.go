package l2cache

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// One slice, two local instruction readers, one on another XCD, and one
// ordinary data client. The test answers each lower read by hand.
type fillRig struct {
	t                                 *testing.T
	s                                 *sim.Simulation
	c                                 *Comp
	inst, other, remote, data, memory messaging.Port
}

func (r *fillRig) Name() string                { return "Client" }
func (*fillRig) NotifyRecv(messaging.Port)     {}
func (*fillRig) NotifyPortFree(messaging.Port) {}
func (r *fillRig) BindPort(slot string, p messaging.Port) {
	p.BindOwner(r, r.Name()+"."+slot)
	r.s.RegisterPort(p)
}

func newFillRig(t *testing.T) *fillRig {
	t.Helper()
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	r := &fillRig{t: t, s: s}
	spec := DefaultSpec()
	spec.NumWays, spec.NumSets, spec.DirLatency, spec.BankLatency = 1, 1, 1, 20
	link := direct.NewConnection("Link", s, spec.Freq)
	bind := func(owner messaging.PortOwner, slot string) messaging.Port {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 8, OutgoingCapacity: 8}).Build()
		owner.BindPort(slot, p)
		link.BindPort(p)
		return p
	}
	r.inst, r.other, r.remote = bind(r, "Inst"), bind(r, "Other"), bind(r, "Remote")
	r.data, r.memory = bind(r, "Data"), bind(r, "Memory")
	spec.Bottom.Destinations = []messaging.RemotePort{r.memory.AsRemote()}
	dir := xcd.NewDirectory(s, "XCD", 2, 64, 64)
	r.c = modeling.MakeBuilder[*Comp](spec).WithSimulation(s).
		WithResources(Resources{XCDDirectory: dir, Storage: mem.MakeStorageBuilder().
			WithSimulation(s).WithCapacity(spec.ByteSize()).Build("Storage")}).Build("L2")
	for _, slot := range []string{"Top", "Bottom", "Control"} {
		bind(r.c, slot)
	}
	dir.AddSlice(0, r.c.Ports.Bottom.AsRemote(), r.c.Ports.Control.AsRemote())
	dir.AddInstructionSource(0, r.inst.AsRemote())
	dir.AddInstructionSource(0, r.other.AsRemote())
	dir.AddInstructionSource(1, r.remote.AsRemote())
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *fillRig) send(src, dst messaging.Port, payload any, rspTo uint64) uint64 {
	id := r.s.NewID()
	dst.Deliver(messaging.Msg{ID: id, Src: src.AsRemote(), Dst: dst.AsRemote(), Payload: payload, RspTo: rspTo})
	return id
}

func (r *fillRig) read(src messaging.Port, addr uint64) uint64 {
	return r.send(src, r.c.Ports.Top, memprotocol.ReadReq{PID: 1, Address: addr, AccessByteSize: 4}, 0)
}

func (r *fillRig) run() {
	r.t.Helper()
	if err := r.s.Run(); err != nil {
		r.t.Fatal(err)
	}
}

// Stop after replies on the forwarding path and before the bank can finish.
func (r *fillRig) beforeInstall() {
	r.t.Helper()
	e := r.s.Engine().(*timing.SerialEngine)
	if err := e.RunUntil(r.c.Spec.Freq.NCyclesLater(6, e.CurrentTime())); err != nil {
		r.t.Fatal(err)
	}
}

func (r *fillRig) answer() {
	r.t.Helper()
	r.run()
	msg, ok := r.memory.RetrieveIncoming()
	if !ok || msg.Payload.(memprotocol.ReadReq).AccessByteSize != 64 {
		r.t.Fatalf("missing 64-byte line fetch: %+v", msg)
	}
	r.send(r.memory, r.c.Ports.Bottom, memprotocol.DataReadyRsp{Data: bytes.Repeat([]byte{0x53}, 64)}, msg.ID)
	r.beforeInstall()
}

func (r *fillRig) receive(port messaging.Port, id uint64) any {
	r.t.Helper()
	msg, ok := port.RetrieveIncoming()
	if !ok || msg.RspTo != id {
		r.t.Fatalf("%s: missing response to %d, got %+v", port.Name(), id, msg)
	}
	return msg.Payload
}

func (r *fillRig) checkRead(src messaging.Port, id uint64) {
	r.t.Helper()
	data := r.receive(src, id).(memprotocol.DataReadyRsp).Data
	if !bytes.Equal(data, []byte{0x53, 0x53, 0x53, 0x53}) {
		r.t.Fatalf("read %d returned %x", id, data)
	}
}

func (r *fillRig) expectEmpty(ports ...messaging.Port) {
	r.t.Helper()
	for _, p := range ports {
		if msg, ok := p.PeekIncoming(); ok {
			r.t.Fatalf("unexpected reply on %s: %+v", p.Name(), msg)
		}
	}
}

type bankObserver struct {
	tasks.NopObserver
	banks []tasks.Task
}

func (o *bankObserver) TaskEnded(task tasks.Task) {
	if task.What == "L2.bank" {
		o.banks = append(o.banks, task)
	}
}

func TestInstructionFillEligibilityAndBankOccupancy(t *testing.T) {
	for _, test := range []struct {
		name          string
		first, second string
		forward       bool
	}{
		{"same port", "inst", "inst", true},
		{"local pair", "inst", "other", false},
		{"other XCD", "remote", "", false},
		{"data", "data", "", false},
		{"mixed", "inst", "data", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newFillRig(t)
			tracker := &bankObserver{}
			r.s.TaskTracker().Subscribe(tracker, r.c)
			ports := map[string]messaging.Port{"inst": r.inst, "other": r.other, "remote": r.remote, "data": r.data}
			p, q := ports[test.first], ports[test.second]
			first := r.read(p, 0x100)
			var second uint64
			if q != nil {
				second = r.read(q, 0x110)
			}
			r.answer()
			if test.forward {
				r.checkRead(p, first)
				r.checkRead(q, second)
			}
			r.expectEmpty(r.inst, r.other, r.remote, r.data, r.memory)
			if !r.c.State.DirectoryState.Sets[0].Blocks[0].IsLocked || r.c.State.BankInflightTransCounts[0] != 1 {
				t.Fatal("bank lane and way must stay occupied until installation")
			}
			r.run()
			if !test.forward {
				r.checkRead(p, first)
				if second != 0 {
					r.checkRead(q, second)
				}
			}
			r.expectEmpty(r.inst, r.other, r.remote, r.data, r.memory)
			if len(tracker.banks) != 1 || tracker.banks[0].EndTime-tracker.banks[0].StartTime < 20*r.c.Spec.Freq.Period() {
				t.Fatalf("expected one full bank traversal, got %+v", tracker.banks)
			}
		})
	}
}

func TestForwardedInstallSurvivesSlotReuseAndCheckpoint(t *testing.T) {
	r := newFillRig(t)
	id := r.read(r.inst, 0x100)
	r.answer()
	reply := r.receive(r.inst, id).(memprotocol.DataReadyRsp)
	// The consumer may modify its buffer before the L2 finishes writing.
	reply.Data[0] = 0xff
	next := r.read(r.inst, 0x100)
	r.beforeInstall()
	r.expectEmpty(r.inst, r.memory)
	if r.c.State.Transactions[0].ReadMeta.ID != next || r.c.State.BankPipelines[0].Size() != 1 {
		t.Fatal("did not recycle the request slot while the install was outstanding")
	}
	path := filepath.Join(t.TempDir(), "fill.chk")
	if err := r.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	restored := newFillRig(t)
	if err := restored.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	for _, rig := range []*fillRig{r, restored} {
		rig.run()
		rig.checkRead(rig.inst, next)
		rig.expectEmpty(rig.inst, rig.memory)
		if !cacheIsQuiescent(&rig.c.State) || rig.c.State.DirectoryState.Sets[0].Blocks[0].IsLocked {
			t.Fatal("bank did not release the way after installing the fill")
		}
	}
}

func TestForwardedInstallOrdersFilteredInvalidation(t *testing.T) {
	r := newFillRig(t)
	id := r.read(r.inst, 0x104)
	r.answer()
	r.checkRead(r.inst, id)
	ctrl := r.send(r.data, r.c.Ports.Control, memcontrolprotocol.Req{
		Command: memcontrolprotocol.CmdInvalidate, PID: 1, Addresses: []uint64{0x10c},
	}, 0)
	r.beforeInstall()
	r.expectEmpty(r.inst, r.data, r.memory)
	r.run()
	if !r.receive(r.data, ctrl).(memcontrolprotocol.Rsp).Success || r.c.State.DirectoryState.Sets[0].Blocks[0].IsValid {
		t.Fatal("invalidation did not wait for and discard the installation")
	}
	r.expectEmpty(r.inst, r.data, r.memory)
}

func TestFlushWaitsForForwardedInstallation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		paused bool
	}{
		{"running filtered flush", false},
		{"pause and flush", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFillRig(t)
			read := r.read(r.inst, 0x104)
			r.answer()
			r.checkRead(r.inst, read)

			request := memcontrolprotocol.Req{Command: memcontrolprotocol.CmdFlush}
			if tc.paused {
				r.control(memcontrolprotocol.CmdPause)
			} else {
				request.PID, request.Addresses = 1, []uint64{0x11c}
			}
			flush := r.send(r.data, r.c.Ports.Control, request, 0)
			r.beforeInstall()
			r.expectEmpty(r.data, r.inst, r.memory)
			if !r.c.State.DirectoryState.Sets[0].Blocks[0].IsLocked {
				t.Fatal("flush released the pending installation")
			}

			r.run()
			reply := r.receive(r.data, flush).(memcontrolprotocol.Rsp)
			if !reply.Success || reply.Command != memcontrolprotocol.CmdFlush || !cacheIsQuiescent(&r.c.State) {
				t.Fatalf("flush did not wait for installation: %+v", reply)
			}
			if paused := cacheState(r.c.State.CacheState) == cacheStatePaused; paused != tc.paused {
				t.Fatalf("paused after flush: %t, want %t", paused, tc.paused)
			}
			if tc.paused {
				r.control(memcontrolprotocol.CmdEnable)
			}
			hit := r.read(r.inst, 0x104)
			r.run()
			r.checkRead(r.inst, hit)
			r.expectEmpty(r.data, r.inst, r.memory)
		})
	}
}

func TestWriteMergedWithInstructionReadWaitsForInstallation(t *testing.T) {
	r := newFillRig(t)
	read := r.read(r.inst, 0x100)
	write := r.send(r.data, r.c.Ports.Top, memprotocol.WriteReq{PID: 1, Address: 0x110, Data: []byte{0xaa}}, 0)
	r.answer()
	r.expectEmpty(r.data, r.inst, r.memory)
	r.run()
	r.checkRead(r.inst, read)
	if _, ok := r.receive(r.data, write).(memprotocol.WriteDoneRsp); !ok {
		t.Fatal("missing merged write acknowledgement")
	}
	if !r.c.State.DirectoryState.Sets[0].Blocks[0].IsDirty || r.c.Resources.Storage.Read(16, 1)[0] != 0xaa {
		t.Fatal("merged data was not written to the bank")
	}
}

func TestForwardingCannotBypassFullQueues(t *testing.T) {
	for _, fullBank := range []bool{false, true} {
		r := newFillRig(t)
		s := &r.c.State
		s.Transactions = []transactionState{{Action: bankWriteFetched, HasRead: true,
			ReadMeta: messaging.Msg{Src: r.inst.AsRemote()}, MSHRTransactionIndices: []int{0}}}
		buf := &s.WriteBufferToBankBufs[0]
		buf.Push(0)
		bank := r.c.Middlewares.Pipeline.bankStages[0]
		if fullBank {
			for s.BankPipelines[0].CanPush() {
				s.BankPipelines[0].Push(1)
			}
			if bank.pullFromBuf() || buf.Size() != 1 || s.MSHRStageBuf.Size() != 0 {
				t.Fatal("forwarding bypassed a full bank")
			}
		} else {
			s.MSHRStageBuf.Push(1)
			if !bank.pullFromBuf() || s.BankPipelines[0].Size() != 1 || len(s.Transactions) != 1 {
				t.Fatal("full response queue did not fall back to a single bank visit")
			}
		}
	}
}

func (r *fillRig) control(cmd memcontrolprotocol.Command) {
	r.t.Helper()
	id := r.send(r.data, r.c.Ports.Control, memcontrolprotocol.Req{Command: cmd}, 0)
	r.run()
	if reply := r.receive(r.data, id).(memcontrolprotocol.Rsp); !reply.Success || reply.Command != cmd {
		r.t.Fatalf("control %v failed: %+v", cmd, reply)
	}
}

func TestPauseAndInvalidateOrResetBeforeInstallation(t *testing.T) {
	for _, reset := range []bool{false, true} {
		r := newFillRig(t)
		observer := &bankObserver{}
		r.s.TaskTracker().Subscribe(observer, r.c)
		read := r.read(r.inst, 0x100)
		r.answer()
		r.checkRead(r.inst, read)
		r.control(memcontrolprotocol.CmdPause)
		if r.c.State.BankInflightTransCounts[0] != 1 || len(observer.banks) != 0 {
			t.Fatal("pause must preserve the pending installation")
		}
		if reset {
			r.control(memcontrolprotocol.CmdReset)
		} else {
			r.control(memcontrolprotocol.CmdInvalidate)
			r.control(memcontrolprotocol.CmdEnable)
		}
		block := r.c.State.DirectoryState.Sets[0].Blocks[0]
		if block.IsValid || block.IsLocked || !cacheIsQuiescent(&r.c.State) || len(observer.banks) != 1 {
			t.Fatalf("reset=%t: installation survived invalidation or leaked a bank task", reset)
		}
		r.expectEmpty(r.inst, r.data, r.memory)
		r.read(r.inst, 0x100)
		r.run()
		r.expectEmpty(r.inst)
		if _, ok := r.memory.RetrieveIncoming(); !ok {
			t.Fatal("read hit a stale instruction line")
		}
	}
}

func TestDrainWaitsForDirtyVictimAfterInstructionReply(t *testing.T) {
	testDrainWaitsForDirtyVictim(t, true)
}

func TestDrainWaitsForDirtyVictimAfterDataReply(t *testing.T) {
	testDrainWaitsForDirtyVictim(t, false)
}

func testDrainWaitsForDirtyVictim(t *testing.T, instruction bool) {
	t.Helper()
	r := newFillRig(t)
	write := r.send(r.data, r.c.Ports.Top, memprotocol.WriteReq{
		PID: 1, Address: 0x200, Data: bytes.Repeat([]byte{0xab}, 64),
	}, 0)
	r.run()
	r.receive(r.data, write)

	client := r.data
	if instruction {
		client = r.inst
	}
	read := r.read(client, 0x100)
	r.run()
	victim, ok := r.memory.RetrieveIncoming()
	if !ok || victim.Payload.(memprotocol.WriteReq).Address != 0x200 {
		t.Fatal("expected dirty victim before fetch")
	}
	r.answer()
	if !instruction {
		r.expectEmpty(client)
		r.run()
	}
	r.checkRead(client, read)
	drain := r.send(r.data, r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdDrain}, 0)
	r.run()
	r.expectEmpty(r.data, r.inst)
	r.send(r.memory, r.c.Ports.Bottom, memprotocol.WriteDoneRsp{}, victim.ID)
	r.run()
	if !r.receive(r.data, drain).(memcontrolprotocol.Rsp).Success || !cacheIsQuiescent(&r.c.State) {
		t.Fatal("drain did not complete after eviction")
	}
}

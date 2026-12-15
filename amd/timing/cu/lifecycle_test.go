package cu

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/scalaratomic"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

func lifecycleInstruction(t *testing.T, c *ComputeUnit, raw []byte) *testInstruction {
	t.Helper()
	decoded, err := c.Decoder.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &testInstruction{ID: c.comp.NewID(), Inst: decoded, Raw: raw}
}

func lifecycleGroup(c *ComputeUnit, waves int) *WorkGroup {
	grid := kernels.NewGridBuilder(c.comp)
	grid.SetKernel(kernels.KernelLaunchInfo{
		CodeObject: &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{}},
		Packet: &kernels.HsaKernelDispatchPacket{GridSizeX: uint32(64 * waves), GridSizeY: 1, GridSizeZ: 1,
			WorkgroupSizeX: uint16(64 * waves), WorkgroupSizeY: 1, WorkgroupSizeZ: 1},
	})
	return c.wrapWG(grid.NextWG(), messaging.Msg{ID: c.comp.NewID(), Payload: protocol.MapWGReq{}})
}

func TestEndProgramWaitsForDataThenPrefetchWithoutRevivingWave(t *testing.T) {
	for _, tracking := range []bool{false, true} {
		t.Run(fmt.Sprint(tracking), func(t *testing.T) { checkEndProgramDrain(t, tracking) })
	}
}

func checkEndProgramDrain(t *testing.T, tracking bool) {
	t.Helper()
	c := checkpointCUWithTracking(t, tracking)
	w := checkpointGroup(c).waves()[0]
	c.WfPools[0].AddWf(w)
	w.setTestInst(lifecycleInstruction(t, c, []byte{0, 0, 0x81, 0xbf}))
	w.execution().State = wavefront.WfRunning
	c.beginInstruction(w, w.InstID())
	scheduler := c.Scheduler.(*SchedulerImpl)
	scheduler.state().Internal = []waveHandle{w.handle}
	fetch := newFakePort("CU.InstMem")
	c.ToInstMem = fetch
	// Issue a genuine prefetch before S_ENDPGM observes the outstanding data.
	if !scheduler.DoFetch() || len(fetch.sent) != 1 {
		t.Fatal("prefetch was not issued")
	}
	w.execution().OutstandingScalarMemAccess = 1
	if scheduler.EvaluateInternalInst() || !w.state().StopFetch {
		t.Fatal("end-program did not wait for data")
	}
	if scheduler.DoFetch() || len(fetch.sent) != 1 {
		t.Fatal("end-program fetched again while waiting for data")
	}
	replaceCUState(t, c)
	w.execution().OutstandingScalarMemAccess = 0
	if !scheduler.EvaluateInternalInst() || w.execution().State != wavefront.WfDraining {
		t.Fatal("end-program did not enter prefetch drain")
	}
	checkDrainCompletion(t, c, w, fetch.sent[0].ID)
}

func checkDrainCompletion(t *testing.T, c *ComputeUnit, w *Wavefront, requestID uint64) {
	t.Helper()
	scheduler := c.Scheduler.(*SchedulerImpl)
	// Trace accounting is deliberately not a lifecycle input.
	w.execution().InFlightInsts = -7
	assertLifecycleHolders(t, c)
	ace := newFakePort("CU.ACE")
	ace.full = true
	c.ToACE = ace
	c.retireGroups()
	if scheduler.DoFetch() || len(ace.sent) != 0 {
		t.Fatal("draining wave fetched or released resources")
	}
	c.handleFetchReturn(messaging.Msg{RspTo: requestID, Payload: memprotocol.DataReadyRsp{Data: make([]byte, 64)}})
	if w.execution().State != wavefront.WfCompleted {
		t.Fatal("final fetch did not finish draining immediately")
	}
	assertLifecycleHolders(t, c)
	c.retireGroups()
	c.retireGroups()
	if liveTestGroups(&c.comp.State) != 1 {
		t.Fatal("ACE backpressure released slots")
	}
	ace.full = false
	c.retireGroups()
	c.retireGroups()
	assertLifecycleHolders(t, c)
	if len(ace.sent) != 1 || liveTestWaves(&c.comp.State) != 0 {
		t.Fatal("completion was not exactly once")
	}
}

func TestAsyncInstructionLifetimeSurvivesAdvanceAndRestore(t *testing.T) {
	for _, kind := range []string{"scalar", "load", "store"} {
		for _, tracking := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/tracking=%t", kind, tracking), func(t *testing.T) { checkAsyncInstruction(t, kind, tracking) })
		}
	}
}

func checkAsyncInstruction(t *testing.T, kind string, tracking bool) {
	t.Helper()
	c := checkpointCUWithTracking(t, tracking)
	w := checkpointGroup(c).waves()[0]
	inst, first, second := prepareAsyncInstruction(t, c, w, kind)
	probe := &asyncCompletionProbe{c: c, id: inst.ID, task: c.comp.State.InstTasks[inst.ID]}
	if tracking {
		c.comp.TaskTracker().Subscribe(probe, c.comp)
	}
	w.execution().State = wavefront.WfReady
	// Advance many instructions while an old async operation still owns its encoding.
	for range 128 {
		w.setTestNextInst(checkpointInstruction(t, c))
		w.issueNext()
		c.beginInstruction(w, w.InstID())
		c.completeInstruction(w, w.InstID())
		if len(c.comp.State.Instructions) != 2 {
			t.Fatal("instruction storage was lost or grew without bound")
		}
	}
	c.rememberInstruction(w.handle, inst.saved())
	if !tracking {
		delete(c.comp.State.InstTasks, inst.ID)
	}
	if !c.comp.State.Instructions[inst.ID].ExecutionPending {
		t.Fatal("re-registration reset execution state")
	}
	assertLifecycleHolders(t, c)
	if !tracking {
		c = roundTripCUState(t, c)
		w = c.wave(w.handle)
	}
	replaceCUState(t, c)
	assertLifecycleHolders(t, c)
	completeAsyncInstruction(t, c, w, kind, inst.ID, first, second)
	if tracking && probe.calls != 1 {
		t.Fatal("async completion callback was not exactly once")
	}
}

func prepareAsyncInstruction(t *testing.T, c *ComputeUnit, w *Wavefront, kind string) (
	*testInstruction, messaging.Msg, messaging.Msg,
) {
	t.Helper()
	raw := []byte{0, 0, 0x50, 0xdc, 0, 0, 0, 0} // flat_load_dword
	if kind == "scalar" {
		raw = []byte{0, 0, 0, 0xc0, 0, 0, 0, 0}
	} // s_load_dword
	if kind == "store" {
		raw = []byte{0, 0, 0x70, 0xdc, 0, 0, 0, 0}
	} // flat_store_dword
	inst := lifecycleInstruction(t, c, raw)
	w.setTestInst(inst)
	c.beginInstruction(w, w.InstID())
	first := messaging.Msg{ID: c.comp.NewID(), Payload: memprotocol.ReadReq{AccessByteSize: 4}}
	second := first
	second.ID = c.comp.NewID()
	if kind == "scalar" {
		w.execution().OutstandingScalarMemAccess = 1
		c.comp.State.Scalar = []ScalarAccessState{
			{Req: first, WF: w.handle, Inst: inst.ID, Register: insts.SReg(0).RegType},
			{Req: second, WF: w.handle, Inst: inst.ID, Register: insts.SReg(1).RegType},
		}
	} else {
		w.execution().OutstandingVectorMemAccess = 1
		w.execution().OutstandingScalarMemAccess = 1
		for _, req := range []messaging.Msg{first, second} {
			record := VectorAccessState{WF: w.handle, Inst: inst.ID,
				Lanes: []LaneState{{Register: insts.VReg(0).RegType, Count: 1}}}
			if kind == "store" {
				record.Write = req
			} else {
				record.Read = req
			}
			c.comp.State.Vector = append(c.comp.State.Vector, record)
		}
	}
	return inst, first, second
}

func completeAsyncInstruction(t *testing.T, c *ComputeUnit, w *Wavefront, kind string,
	instructionID uint64, first, second messaging.Msg) {
	t.Helper()
	respond := func(req messaging.Msg) {
		rsp := messaging.Msg{RspTo: req.ID, Payload: memprotocol.DataReadyRsp{Data: []byte{43, 0, 0, 0}}}
		switch kind {
		case "scalar":
			c.handleScalarDataLoadReturn(rsp)
		case "load":
			c.handleVectorDataLoadReturn(rsp)
		case "store":
			c.handleVectorDataStoreRsp(rsp)
		}
	}
	respond(second)
	if !c.comp.State.Instructions[instructionID].ExecutionPending {
		t.Fatal("first response retired instruction before its sibling")
	}
	respond(first)
	if _, ok := c.comp.State.Instructions[instructionID]; ok {
		t.Fatal("completed async instruction leaked")
	}
	if w.execution().OutstandingScalarMemAccess != 0 || w.execution().OutstandingVectorMemAccess != 0 {
		t.Fatal("memory counts did not drain")
	}
	if kind == "scalar" && c.comp.State.SRegisters[0] != 43 {
		t.Fatal("restored scalar response lost data")
	}
	if kind == "load" && c.comp.State.VRegisters[0][0] != 43 {
		t.Fatal("restored vector response lost data")
	}
	assertLifecycleHolders(t, c)
}

func TestSampledWaitingSurvivesCheckpointAndPartialCompletion(t *testing.T) {
	c, simulation := checkpointCUAndSimulation(t, false)
	g := lifecycleGroup(c, 2)
	for i, w := range g.waves() {
		w.execution().State = wavefront.WfSampledWaiting
		c.scheduleSampledCompletion(timing.VTimeInPicoSec(1000+i*1000), w.handle)
	}
	assertLifecycleHolders(t, c)
	if len(testPendingCompletions(t, c)) != 2 {
		t.Fatal("sampled event audit missed queued waves")
	}
	var archive bytes.Buffer
	if err := simulation.Engine().(*timing.SerialEngine).SaveCheckpoint(&archive); err != nil {
		t.Fatal(err)
	}
	var state bytes.Buffer
	if err := c.comp.SaveCheckpoint(&state); err != nil {
		t.Fatal(err)
	}
	restored, restoredSimulation := checkpointCUAndSimulation(t, false)
	if err := restored.comp.LoadCheckpoint(&state); err != nil {
		t.Fatal(err)
	}
	if err := restoredSimulation.Engine().(*timing.SerialEngine).LoadCheckpoint(&archive); err != nil {
		t.Fatal(err)
	}
	assertLifecycleHolders(t, restored)
	ace := newFakePort("CU.ACE")
	ace.full = true
	restored.ToACE = ace
	if err := restoredSimulation.Engine().(*timing.SerialEngine).RunUntil(1500); err != nil {
		t.Fatal(err)
	}
	if restored.wave(g.state().Waves[0]).execution().State != wavefront.WfCompleted ||
		restored.wave(g.state().Waves[1]).execution().State != wavefront.WfSampledWaiting {
		t.Fatal("partial sampled completion released peers")
	}
	assertLifecycleHolders(t, restored)
	if err := restoredSimulation.Engine().(*timing.SerialEngine).RunUntil(2500); err != nil {
		t.Fatal(err)
	}
	assertLifecycleHolders(t, restored)
	if liveTestWaves(&restored.comp.State) != 2 || len(ace.sent) != 0 {
		t.Fatal("sampled completion bypassed ACE backpressure")
	}
	ace.full = false
	if err := restoredSimulation.Engine().Run(); err != nil {
		t.Fatal(err)
	}
	assertLifecycleHolders(t, restored)
	if len(ace.sent) != 1 || liveTestWaves(&restored.comp.State) != 0 {
		t.Fatal("sampled completion did not release exactly once")
	}
}

func TestPipelineLifecycleHoldersAtEveryTick(t *testing.T) {
	for _, scoreboard := range []bool{false, true} {
		t.Run(fmt.Sprint(scoreboard), func(t *testing.T) { checkPipelineLifecycle(t, scoreboard) })
	}
}
func checkPipelineLifecycle(t *testing.T, scoreboard bool) {
	t.Helper()
	spec := DefaultSpec()
	spec.RegisterScoreboard = scoreboard
	spec.VectorMemModules = mem.AddressMapper{Destinations: []messaging.RemotePort{"VectorMem"}}
	c, simulation := checkpointCUAndSimulation(t, false, spec)
	w := checkpointGroup(c).waves()[0]
	// Scalar/vector ALU, async scalar/vector loads, then s_endpgm.
	code := []byte{0x81, 0, 0x80, 0xbe, 0x81, 2, 0, 0x7e,
		0, 0, 0, 0xc0, 0, 0, 0, 0, 0, 0, 0x50, 0xdc, 0, 0, 0, 0, 0, 0, 0x81, 0xbf}
	scalar, vector := newFakePort("CU.ScalarMem"), newFakePort("CU.VectorMem")
	scalar.full = true
	vector.full = true
	c.ToScalarMem = scalar
	c.ToVectorMem = vector
	w.execution().InstBuffer = code
	w.execution().State = wavefront.WfReady
	w.SetEXEC(^uint64(0))
	w.group().raw().CodeObject.HasSymbol = true
	w.group().raw().CodeObject.Symbol.Size = uint64(len(code))
	c.WfPools[0].AddWf(w)
	ace := newFakePort("CU.ACE")
	ace.full = true
	c.ToACE = ace
	seen := runLifecyclePipeline(t, c, simulation.Engine().(*timing.SerialEngine), w, scalar, vector)
	simd := "SIMD"
	if scoreboard {
		simd = "SIMD slot"
	}
	for _, kind := range []string{"decoder", "read stage", "exec stage", "write stage", simd, "internal",
		"scalar request buffer", "vector instruction pipeline", "vector instruction output",
		"transaction pipeline", "transaction output", "coalescing"} {
		if !seen[kind] {
			t.Fatalf("test did not traverse %s", kind)
		}
	}
	if w.execution().State != wavefront.WfCompleted {
		t.Fatal("pipeline did not reach drained state")
	}
	ace.full = false
	c.Tick()
	assertLifecycleHolders(t, c)
	if len(ace.sent) != 1 || len(c.comp.State.Instructions) != 0 {
		t.Fatal("pipeline lifetime leaked")
	}
}
func runLifecyclePipeline(
	t *testing.T, c *ComputeUnit, engine *timing.SerialEngine, w *Wavefront, scalar, vector *fakePort,
) map[string]bool {
	t.Helper()
	scalarSent, vectorSent := 0, 0
	seen := make(map[string]bool)
	for cycle := 0; cycle < 200 && w.execution().State != wavefront.WfCompleted; cycle++ {
		// Fake ports do not notify the CU, so tick each edge of simulated time.
		c.comp.TickLater()
		if err := engine.RunUntil(c.comp.Spec.Freq.NextTick(engine.CurrentTime())); err != nil {
			t.Fatal(err)
		}
		assertLifecycleHolders(t, c)
		for _, holders := range testOperationHolders(c) {
			for _, kind := range holders {
				seen[kind] = true
			}
		}
		if cycle == 4 {
			replaceCUState(t, c)
			c.comp.State.AfterCheckpointLoad(c.comp)
		}
		if seen["scalar request buffer"] {
			scalar.full = false
		}
		if seen["transaction output"] {
			vector.full = false
		}
		scalarSent = deliverLifecycleReads(scalar, scalarSent)
		vectorSent = deliverLifecycleReads(vector, vectorSent)
	}
	return seen
}

func TestBarrierPeersTreatDrainingWaveAsExecutionEnded(t *testing.T) {
	c := checkpointCU(t)
	g := lifecycleGroup(c, 3)
	waves := g.waves()
	for _, w := range waves {
		c.WfPools[0].AddWf(w)
	}
	scheduler := c.Scheduler.(*SchedulerImpl)
	end := func(w *Wavefront) {
		w.setTestInst(lifecycleInstruction(t, c, []byte{0, 0, 0x81, 0xbf}))
		w.execution().State = wavefront.WfRunning
		c.beginInstruction(w, w.InstID())
		scheduler.state().Internal = []waveHandle{w.handle}
		scheduler.EvaluateInternalInst()
	}
	req := messaging.Msg{ID: c.comp.NewID(), Payload: memprotocol.ReadReq{AccessByteSize: 4}}
	c.comp.State.InstFetch = []FetchState{{Req: req, WF: waves[0].handle}}
	waves[0].execution().IsFetching = true
	end(waves[0])
	barrier := waves[1]
	barrier.setTestInst(lifecycleInstruction(t, c, []byte{0, 0, 0x8a, 0xbf}))
	barrier.execution().State = wavefront.WfRunning
	c.beginInstruction(barrier, barrier.InstID())
	scheduler.state().Internal = []waveHandle{barrier.handle}
	scheduler.EvaluateInternalInst()
	assertLifecycleHolders(t, c)
	if barrier.execution().State != wavefront.WfAtBarrier {
		t.Fatal("barrier did not wait for live peer")
	}
	end(waves[2])
	if waves[0].execution().State != wavefront.WfDraining || barrier.execution().State != wavefront.WfReady {
		t.Fatal("end-program revived draining peer or failed to release barrier")
	}
	assertLifecycleHolders(t, c)
	c.handleFetchReturn(messaging.Msg{RspTo: req.ID, Payload: memprotocol.DataReadyRsp{Data: make([]byte, 4)}})
	end(barrier)
	assertLifecycleHolders(t, c)
	ace := newFakePort("CU.ACE")
	c.ToACE = ace
	c.retireGroups()
	assertLifecycleHolders(t, c)
	if len(ace.sent) != 1 {
		t.Fatal("multiwave completion did not retire")
	}
}

func deliverLifecycleReads(port *fakePort, start int) int {
	for _, req := range port.sent[start:] {
		size := req.Payload.(memprotocol.ReadReq).AccessByteSize
		port.incoming = append(port.incoming, messaging.Msg{RspTo: req.ID,
			Payload: memprotocol.DataReadyRsp{Data: make([]byte, size)}})
	}
	return len(port.sent)
}

// A completion callback must still see the pending instruction even after the
// wave has advanced. Deletion is allowed only after this callback returns.
type asyncCompletionProbe struct {
	tasks.NopObserver
	c        *ComputeUnit
	id, task uint64
	calls    int
}

func (p *asyncCompletionProbe) TaskEnded(task tasks.Task) {
	if task.ID != p.task {
		return
	}
	p.c.instruction(p.id)
	if !p.c.comp.State.Instructions[p.id].ExecutionPending {
		panic("instruction retired before callback")
	}
	p.calls++
}

func TestCoherentDecrementWaitsForWriteback(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	// s_atomic_dec s40, s[68:69], 0x24 glc
	dec := lifecycleInstruction(t, c, []byte{0x22, 0x0a, 0x33, 0xc2, 0x24, 0, 0, 0})
	w.setTestInst(dec)
	w.WriteOperand(dec.Base, 0, 0x100001000)
	w.WriteOperand(dec.Data, 0, 3)
	c.beginInstruction(w, w.InstID())
	c.ScalarUnit.AcceptWave(w)
	c.ScalarUnit.Run()
	c.ScalarUnit.Run()
	port := c.comp.Ports.CoherentScalar[0]
	req, ok := port.RetrieveOutgoing()
	want := scalaratomic.Request{PID: w.PID(), Address: 0x100001024, Op: scalaratomic.Decrement, Value: 3}
	if !ok || req.Dst != spec.CoherentScalar || req.Payload != want || w.execution().OutstandingScalarMemAccess != 1 {
		t.Fatalf("decrement issue %+v outstanding %d", req, w.execution().OutstandingScalarMemAccess)
	}
	// s_waitcnt lgkmcnt(0) must hold this wave until the old counter is visible.
	w.setTestInst(lifecycleInstruction(t, c, []byte{0x7f, 0xc0, 0x8c, 0xbf}))
	w.execution().State = wavefront.WfRunning
	c.beginInstruction(w, w.InstID())
	s := c.Scheduler.(*SchedulerImpl)
	s.state().Internal = []waveHandle{w.handle}
	if s.EvaluateInternalInst() || w.ReadOperand(dec.Data, 0) != 3 {
		t.Fatal("early wait completion or writeback")
	}
	port.Deliver(messaging.Msg{ID: c.comp.NewID(), RspTo: req.ID, Payload: scalaratomic.Response{Value: 2}})
	if !c.processInput() || w.execution().OutstandingScalarMemAccess != 0 || w.ReadOperand(dec.Data, 0) != 2 {
		t.Fatal("missing decrement writeback or completion")
	}
	if !s.EvaluateInternalInst() || w.execution().State != wavefront.WfReady || w.PC() != 12 {
		t.Fatal("wave did not resume after s_waitcnt")
	}
}

func TestGlobalAddHoldsBothCountersAcrossEarlyResponse(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	op := lifecycleInstruction(t, c, []byte{0, 0x80, 9, 0xdd, 2, 3, 12, 2})
	w.setTestInst(op)
	w.SetEXEC(5)
	c.beginInstruction(w, w.InstID())
	port := c.comp.Ports.CoherentScalar[0]
	for idx, lane := range []int{0, 2} {
		if !c.issueGlobalLane(w) {
			t.Fatal("issue", lane)
		}
		req, ok := port.RetrieveOutgoing()
		if !ok || req.Payload.(scalaratomic.Request).Op != scalaratomic.Add {
			t.Fatal("missing atomic")
		}
		port.Deliver(messaging.Msg{ID: c.comp.NewID(), RspTo: req.ID, Payload: scalaratomic.Response{Value: uint32(9 + idx)}})
		if !c.processInput() || w.ReadOperand(op.Dst, lane) != uint64(9+idx) {
			t.Fatal("wrong return lane")
		}
		if w.execution().OutstandingVectorMemAccess != 1-idx || w.execution().OutstandingScalarMemAccess != 1-idx {
			t.Fatal("wait counters", idx)
		}
	}
}

func TestOrderedGlobalSelection(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	for _, opcode := range []byte{0x54, 0x74} {
		for _, sc := range []byte{0xdc, 0xde} {
			inst := lifecycleInstruction(t, c, []byte{0, 0x80, opcode, sc, 12, 4, 0x7f, 8})
			w.setTestInst(inst)
			w.SetEXEC(3)
			w.WriteOperand(inst.Addr, 0, 0)
			w.WriteOperand(inst.Addr, 1, 8)
			if c.orderedGlobal(w) != (sc == 0xde) {
				t.Fatal("SC1 selection", opcode, sc)
			}
			w.WriteOperand(inst.Addr, 1, 12)
			if c.orderedGlobal(w) {
				t.Fatal("unaligned pair bypassed coalescer")
			}
		}
	}
}

// A partial vmcnt wait counts completions, not their identities. If an
// independent response bypasses an older one, vmcnt(1) would incorrectly
// allow the consumer of the older load to use stale VGPRs.
func TestOrderedVectorIssueFence(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	c.WfPools[0].AddWf(w)
	arb := NewIssueArbiter(c)
	w.execution().State = wavefront.WfReady
	w.SetEXEC(1)
	w.setTestNextInst(lifecycleInstruction(t, c, []byte{0, 0x80, 0x54, 0xde, 12, 0, 0x7f, 8}))
	w.execution().OutstandingVectorMemAccess = 1
	if len(arb.Arbitrate(c.WfPools)) != 0 {
		t.Error("ordered pair overtook an older ordinary load")
	}
	w.execution().OutstandingVectorMemAccess = 0
	if len(arb.Arbitrate(c.WfPools)) != 1 {
		t.Fatal("older load drained but ordered pair blocked")
	}
	w.issueNext()
	c.beginInstruction(w, w.InstID())
	if !c.issueGlobalLane(w) {
		t.Fatal("load pair issue")
	}
	req, ok := c.comp.Ports.CoherentScalar[0].RetrieveOutgoing()
	if !ok {
		t.Fatal("missing pair")
	}
	c.UpdatePCAndSetReady(w)
	w.setTestNextInst(lifecycleInstruction(t, c, []byte{0, 0x80, 0x50, 0xdc, 12, 0, 0x7f, 4}))
	if len(arb.Arbitrate(c.WfPools)) != 0 || arb.fairVectorWave(c.WfPools) != 0 {
		t.Error("younger ordinary load can release vmcnt(1) before the ordered load returns")
	}
	c.handleScalarDataLoadReturn(messaging.Msg{RspTo: req.ID, Payload: scalaratomic.Response{Value: 11, High: 19}})
	if len(arb.Arbitrate(c.WfPools)) != 1 || w.ReadOperand(insts.NewVRegOperand(8, 8, 2), 0) != 19<<32|11 {
		t.Fatal("pair writeback did not release younger issue")
	}
}

func TestOrderedStorePairAcrossCheckpoint(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	inst := lifecycleInstruction(t, c, []byte{0, 0x80, 0x74, 0xde, 12, 4, 0x7f, 0})
	w.setTestInst(inst)
	w.SetEXEC(3)
	for lane := range 2 {
		w.WriteOperand(inst.Addr, lane, uint64(8*lane))
		w.WriteOperand(inst.Data, lane, uint64(lane)+3<<32)
		w.WriteOperand(inst.Dst, lane, 91)
	}
	c.beginInstruction(w, w.InstID())
	u := c.VectorMemUnit.(*VectorMemoryUnit)
	u.state().Instructions++
	u.state().InstructionsOutput.Push(vectorMemInst{Handle: w.handle})
	var ids [2]uint64
	for lane := range 2 {
		if !u.execute() {
			t.Fatal("issue", lane)
		}
		req, ok := c.comp.Ports.CoherentScalar[0].RetrieveOutgoing()
		expected := scalaratomic.Request{PID: w.PID(), Address: uint64(8 * lane),
			Op: scalaratomic.StorePair, Value: uint32(lane), High: 3}
		if !ok || req.Payload != expected {
			t.Fatal("store pair", req)
		}
		ids[lane] = req.ID
		if lane == 0 {
			c = roundTripCUState(t, c)
			w = c.wave(w.handle)
			u = c.VectorMemUnit.(*VectorMemoryUnit)
		}
	}
	for _, id := range ids {
		c.handleScalarDataLoadReturn(messaging.Msg{RspTo: id, Payload: scalaratomic.Response{Value: 0xff}})
	}
	if w.ReadOperand(inst.Dst, 0) != 91 || w.ReadOperand(inst.Dst, 1) != 91 ||
		w.execution().OutstandingVectorMemAccess != 0 ||
		w.execution().OutstandingScalarMemAccess != 0 || w.state().CoherentIssue.Inst != 0 {
		t.Fatal("store overwrote a register or retained a pending request")
	}
}

func TestOrderedEmptyMask(t *testing.T) {
	spec := DefaultSpec()
	spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
	c := checkpointCU(t, spec)
	w := checkpointGroup(c).waves()[0]
	w.setTestInst(lifecycleInstruction(t, c, []byte{0, 0x80, 9, 0xdd, 2, 3, 12, 2}))
	w.SetEXEC(0)
	c.beginInstruction(w, w.InstID())
	if !c.issueGlobalLane(w) || w.execution().InFlightInsts != 0 || len(c.comp.State.Scalar) != 0 ||
		w.execution().OutstandingVectorMemAccess != 0 || w.execution().OutstandingScalarMemAccess != 0 {
		t.Fatal("empty EXEC should retire immediately")
	}
}

func TestGlobalMinAndCompareSwapIssue(t *testing.T) {
	for _, tc := range []struct {
		code byte
		op   scalaratomic.Operation
		high uint32
	}{
		{0x05, scalaratomic.CompareSwap, 17},
		{0x15, scalaratomic.UnsignedMin, 0},
	} {
		spec := DefaultSpec()
		spec.IsCDNA3, spec.CoherentScalar = true, "Atomic.Top"
		c := checkpointCU(t, spec)
		w := checkpointGroup(c).waves()[0]
		op := lifecycleInstruction(t, c, []byte{0, 0x80, tc.code, 0xdd, 2, 4, 0x7f, 0})
		w.setTestInst(op)
		w.SetEXEC(1)
		w.WriteOperand(op.Addr, 0, 0x100000004)
		w.WriteOperand(insts.NewVRegOperand(4, 4, 2), 0, (17<<32)|23)
		c.beginInstruction(w, w.InstID())
		if !c.orderedGlobal(w) || !c.issueGlobalLane(w) {
			t.Fatal("atomic did not enter the ordered service")
		}
		req, ok := c.comp.Ports.CoherentScalar[0].RetrieveOutgoing()
		want := scalaratomic.Request{PID: w.PID(), Address: 0x100000004, Op: tc.op, Value: 23, High: tc.high}
		if !ok || req.Payload != want {
			t.Fatalf("got %+v, want %+v", req.Payload, want)
		}
	}
}

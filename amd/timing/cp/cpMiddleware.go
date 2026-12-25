package cp

import (
	"github.com/sarchlab/akita/v5/mem/datamoverprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/dispatching"
)

// cpMiddleware handles the data-path duties of the Command Processor: kernel
// launching (through the dispatchers), memory copies (through the host copy
// mover), and cache flush requests from the driver.
type cpMiddleware struct {
	comp *Comp

	dispatchers []dispatching.Dispatcher
}

func (m *cpMiddleware) toDriver() messaging.Port {
	return m.comp.Ports.ToDriver
}

func (m *cpMiddleware) toHostMover() messaging.Port {
	return m.comp.Ports.ToHostMover
}

func (m *cpMiddleware) Tick() bool {
	madeProgress := false

	madeProgress = m.tickDispatchers() || madeProgress
	madeProgress = m.processReqFromDriver() || madeProgress
	madeProgress = m.stepQueues() || madeProgress
	madeProgress = m.processRspFromHostMover() || madeProgress

	return madeProgress
}

func (m *cpMiddleware) tickDispatchers() (madeProgress bool) {
	for die, cycles := range m.comp.State.XCDIssueCycles {
		if cycles > 0 {
			m.comp.State.XCDIssueCycles[die]--
			madeProgress = true
		}
	}
	track := m.tracksKernels()
	for i, d := range m.dispatchers {
		busy := track && d.IsDispatching() && !m.isCopyKernel(i)
		madeProgress = d.Tick() || madeProgress
		if busy && !d.IsDispatching() {
			m.comp.State.KernelsDone++
			m.comp.State.LastWavesDone, m.comp.State.LastKernelWaves = m.kernelWaves(i)
		}
	}

	return madeProgress
}

// isCopyKernel reports whether dispatcher i runs a copy kernel of the driver,
// which is a memory copy and not a kernel of the workload.
func (m *cpMiddleware) isCopyKernel(i int) bool {
	if i >= len(m.comp.State.Dispatchers) {
		return false
	}
	req, ok := m.comp.State.Dispatchers[i].Dispatching.Payload.(protocol.LaunchKernelReq)

	return ok && req.InternalCopy
}

// kernelWaves tells when the work-groups of the kernel that dispatcher i
// served last ended, and how long they ran.
func (m *cpMiddleware) kernelWaves(i int) (done, ran timing.VTimeInPicoSec) {
	if i >= len(m.comp.State.Dispatchers) {
		return m.comp.CurrentTime(), 0
	}
	d := &m.comp.State.Dispatchers[i]

	return d.WavesDone, d.WavesDone - d.WavesFrom
}

func (m *cpMiddleware) processReqFromDriver() bool {
	msg, ok := m.toDriver().PeekIncoming()
	if !ok {
		return false
	}

	switch msg.Payload.(type) {
	case protocol.LaunchKernelReq:
		if msg.Payload.(protocol.LaunchKernelReq).Doorbell != 0 {
			return m.doorbell(msg)
		}
		if id := m.comp.State.Admission.ReqID; id != 0 && id != msg.ID {
			return false
		}
		return m.processLaunchKernelReq(msg)
	case protocol.FlushReq:
		// A queued admission, like a launch held at this port, retains
		// the cache-control sequence through dispatcher hand-off.
		if m.comp.State.Admission.ReqID != 0 {
			return false
		}
		return m.processFlushReq(msg)
	case protocol.HostCopyReq:
		req := msg

		return m.processMemCopyReq(req)
	}

	// Control requests are left in the queue for the control middleware.
	return false
}

func (m *cpMiddleware) processRspFromHostMover() bool {
	msg, ok := m.toHostMover().PeekIncoming()
	if !ok {
		return false
	}

	switch msg.Payload.(type) {
	case datamoverprotocol.Rsp:
		rsp := msg

		return m.processMemCopyRsp(rsp)
	}

	panic("never")
}

func (m *cpMiddleware) processMemCopyRsp(rsp messaging.Msg) bool {
	if !m.toDriver().CanSend() {
		return false
	}

	originalReq, ok := m.comp.State.HostCopies[rsp.RspTo]
	if !ok {
		panic("cp: unknown host move response")
	}
	delete(m.comp.State.HostCopies, rsp.RspTo)

	rspToDriver := messaging.Msg{ID: m.comp.NewID(),
		Src:   m.toDriver().AsRemote(),
		Dst:   originalReq.Src,
		RspTo: originalReq.ID, Payload: protocol.GeneralRsp{},
		TrafficBytes: 4}

	m.toDriver().Send(rspToDriver)
	m.toHostMover().RetrieveIncoming()

	m.comp.TaskTracker().EndReqIn(m.comp.State.CopyRecvTasks[originalReq.ID])
	delete(m.comp.State.CopyRecvTasks, originalReq.ID)
	// End the sender-side task of the cloned request that was sent to the
	// host copy mover.
	m.comp.TaskTracker().EndReqOut(m.comp.State.CopySendTasks[rsp.RspTo])
	delete(m.comp.State.CopySendTasks, rsp.RspTo)

	return true
}

// A host-copy dispatch follows range maintenance, which can have just
// published a local write from another XCD, in addition to RDMA writes.
func (m *cpMiddleware) needsAcquire(req protocol.LaunchKernelReq) bool {
	if !m.comp.Spec.WritebackL2OnKernelCompletion {
		return false
	}
	d := m.comp.Resources.XCDDirectory
	if req.InternalCopy {
		return d.HasWrites()
	}
	return d.HasExternalWrites()
}

func (m *cpMiddleware) processLaunchKernelReq(req messaging.Msg) bool {
	state := &m.comp.State
	if state.CtrlSeq != ctrlSeqNone {
		return false
	}

	index := m.findAvailableDispatcher()
	if index < 0 {
		return false
	}
	d := m.dispatchers[index]

	// The request is admitted first (see admission.go).
	ready, progress := m.admit(req)
	if !ready {
		return progress
	}

	// The L1 caches are not coherent, so they must drop the lines that
	// previous kernels and copies may have made stale before the kernel
	// starts (the acquire at kernel start). The request stays in the buffer
	// while the kernel-start sequence runs; see ctrlMiddleware.go.
	launch := req.Payload.(protocol.LaunchKernelReq)
	if state.KernelStartReqID != req.ID {
		needAcquire := m.needsAcquire(launch)
		state.WaitingForL2Acquire = needAcquire && m.ctrlMW().l2OpsStarted()
		if state.WaitingForL2Acquire {
			return false
		}
		state.AcquireRemoteWrites = needAcquire
		state.KernelStartReqID = req.ID
		state.RestartL1I = m.comp.Spec.RestartInstructionStream && state.KernelsDone > 0 &&
			!launch.InternalCopy && !m.anyKernelInFlight()
		state.KernelStartCode = nil
		if m.comp.Spec.InvalidateL2CodeOnKernelStart {
			state.KernelStartCode = launch.CodeRanges
		}
		m.ctrlMW().startSeq(ctrlSeqKernelStart)

		if state.CtrlSeq != ctrlSeqNone {
			return true
		}
	}

	state.KernelStartReqID = 0
	state.RestartL1I = false
	state.KernelStartCode = nil

	if m.comp.Resources.Sampler != nil && !m.comp.Resources.Sampler.IfDisable() {
		m.comp.Resources.Sampler.Reset()
	}
	m.scheduleLaunch(index, launch)
	state.LastDispatchWasCopy = launch.InternalCopy
	state.Admission = admissionState{}
	d.StartDispatching(req)

	if launch.Doorbell != 0 {
		return true
	}

	// A dispatcher was free, so the kernel launch is admitted now. If it had to
	// wait in the incoming buffer for a free dispatcher, this marks the
	// resolution of that wait on the buffer task.
	m.toDriver().AddIncomingMilestone(tasks.Reason(tasks.MilestoneKindHardwareResource, m.comp.Name()+".dispatcher"))

	m.toDriver().RetrieveIncoming()

	return true
}

// scheduleLaunch delays the first wave inside the measured interval, so
// the dispatch floor and L1 instruction restart account for the same time.
func (m *cpMiddleware) scheduleLaunch(index int, launch protocol.LaunchKernelReq) {
	spec, state := &m.comp.Spec, &m.comp.State
	launchDelay := state.Admission.IdleDelay
	if spec.IdleAtDispatch && !launch.InternalCopy {
		launchDelay = m.idleExitCycles(launch.InternalCopy)
	}
	if scope, ok := launch.Packet.AcquireFence(); ok && scope == kernels.FenceScopeSystem && !launch.InternalCopy {
		launchDelay += spec.SystemFenceCycles
	}
	if launchDelay > 0 {
		state.Dispatchers[index].LaunchDelay = launchDelay
	}
	if m.ctrlMW().holdsL1I() {
		// Counted from the first work-group, which the dispatcher issues
		// after this kernel's launch overhead.
		wait := launchDelay + m.comp.Spec.SubsequentKernelLaunchOverhead + m.comp.Spec.InstructionResumeCycles
		state.L1IResume = l1iResumeState{Pending: true,
			At: m.comp.Spec.Freq.NCyclesLater(wait, m.comp.CurrentTime())}
		m.comp.TickAt(state.L1IResume.At)
	}
}

// findAvailableDispatcher returns the index of a free dispatcher, or -1.
func (m *cpMiddleware) findAvailableDispatcher() int {
	for i, d := range m.dispatchers {
		if !d.IsDispatching() {
			return i
		}
	}

	return -1
}

// processFlushReq starts the cache-flush control sequence. See
// ctrlMiddleware.go for the control-verb mapping.
func (m *cpMiddleware) processFlushReq(req messaging.Msg) bool {
	state := &m.comp.State
	if state.CtrlSeq != ctrlSeqNone {
		return false
	}

	// The previous flush's completion may still be queued in
	// PendingDriverRsps; it reads CurrFlushReq when sent, so wait until
	// that response has gone out and cleared it.
	if state.CurrFlushReq.ID != 0 {
		return false
	}

	// Cache maintenance shares the L2 control ports, so it waits
	// for the L2 maintenance of pages that has started, including the
	// Invalidate that follows each Flush. It goes before the maintenance
	// that has not started: none starts while the flush is next at this
	// port or runs (see startL2Ops).
	if m.ctrlMW().l2OpsStarted() {
		return false
	}

	state.CurrFlushReq = req
	m.ctrlMW().startSeq(ctrlSeqFlush)

	m.toDriver().RetrieveIncoming()

	m.comp.State.FlushTaskID = m.comp.TaskTracker().StartReqIn(m.comp, req)

	return true
}

func (m *cpMiddleware) ctrlMW() *ctrlMiddleware { return m.comp.Middlewares.Control }

func (m *cpMiddleware) processMemCopyReq(req messaging.Msg) bool {
	state := &m.comp.State
	if state.CtrlSeq != ctrlSeqNone {
		return false
	}

	if !m.toHostMover().CanSend() {
		return false
	}

	copyReq := req.Payload.(protocol.HostCopyReq)
	move := hostCopyMove(copyReq)
	cloned := messaging.Msg{ID: m.comp.NewID(), Src: m.toHostMover().AsRemote(), Dst: m.comp.Spec.HostMover, Payload: move}
	state.HostCopies[cloned.ID] = req
	m.comp.State.CopyRecvTasks[req.ID] = m.comp.TaskTracker().StartReqIn(m.comp, req)
	m.comp.State.CopySendTasks[cloned.ID] = m.comp.TaskTracker().
		StartReqOut(m.comp, cloned, m.comp.State.CopyRecvTasks[req.ID])
	m.toHostMover().Send(cloned)

	// The downstream port to the host copy mover was free, so the copy is admitted
	// now. If it had to wait in the incoming buffer for the port to drain, this
	// marks the resolution of that wait on the buffer task.
	m.toDriver().AddIncomingMilestone(tasks.Reason(tasks.MilestoneKindNetworkBusy, "ToHostMover"))

	m.toDriver().RetrieveIncoming()

	return true
}

func (m *cpMiddleware) Handle(timing.Event) bool { return m.Tick() }

// hostCopyMove is the data move of a host copy. The host is outside the GPU.
func hostCopyMove(req protocol.HostCopyReq) datamoverprotocol.Req {
	if req.ByteSize == 0 {
		panic("cp: empty host copy")
	}

	switch req.Direction {
	case protocol.HostToDevice:
		return datamoverprotocol.Req{
			SrcAddress: req.HostAddress, DstAddress: req.DeviceAddress, ByteSize: req.ByteSize,
			SrcSide: datamoverprotocol.SideOutside, DstSide: datamoverprotocol.SideInside,
		}
	case protocol.DeviceToHost:
		return datamoverprotocol.Req{
			SrcAddress: req.DeviceAddress, DstAddress: req.HostAddress, ByteSize: req.ByteSize,
			SrcSide: datamoverprotocol.SideInside, DstSide: datamoverprotocol.SideOutside,
		}
	default:
		panic("cp: unknown host copy direction")
	}
}

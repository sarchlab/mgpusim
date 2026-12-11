package cp

import (
	"github.com/sarchlab/akita/v5/mem/datamoverprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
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
	for _, d := range m.dispatchers {
		madeProgress = d.Tick() || madeProgress
	}

	return madeProgress
}

func (m *cpMiddleware) processReqFromDriver() bool {
	msg, ok := m.toDriver().PeekIncoming()
	if !ok {
		return false
	}

	switch msg.Payload.(type) {
	case protocol.LaunchKernelReq:
		req := msg

		return m.processLaunchKernelReq(req)
	case protocol.FlushReq:
		req := msg

		return m.processFlushReq(req)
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

func (m *cpMiddleware) processLaunchKernelReq(
	req messaging.Msg,
) bool {
	state := &m.comp.State
	if state.CtrlSeq != ctrlSeqNone {
		return false
	}

	d := m.findAvailableDispatcher()
	if d == nil {
		return false
	}

	// The L1 caches are not coherent, so they must drop the lines that
	// previous kernels and copies may have made stale before the kernel
	// starts (the acquire at kernel start). The request stays in the buffer
	// while the kernel-start sequence runs; see ctrlMiddleware.go.
	if state.KernelStartReqID != req.ID {
		needAcquire := m.needsAcquire(req.Payload.(protocol.LaunchKernelReq))
		state.WaitingForL2Acquire = needAcquire && m.ctrlMW().l2OpsStarted()
		if state.WaitingForL2Acquire {
			return false
		}
		state.AcquireRemoteWrites = needAcquire
		state.KernelStartReqID = req.ID
		state.KernelStartCode = nil
		if m.comp.Spec.InvalidateL2CodeOnKernelStart {
			state.KernelStartCode = req.Payload.(protocol.LaunchKernelReq).CodeRanges
		}
		m.ctrlMW().startSeq(ctrlSeqKernelStart)

		if state.CtrlSeq != ctrlSeqNone {
			return true
		}
	}

	state.KernelStartReqID = 0
	state.KernelStartCode = nil

	if m.comp.Resources.Sampler != nil && !m.comp.Resources.Sampler.IfDisable() {
		m.comp.Resources.Sampler.Reset()
	}
	d.StartDispatching(req)

	// A dispatcher was free, so the kernel launch is admitted now. If it had to
	// wait in the incoming buffer for a free dispatcher, this marks the
	// resolution of that wait on the buffer task.
	m.toDriver().AddIncomingMilestone(tasks.Reason(tasks.MilestoneKindHardwareResource, m.comp.Name()+".dispatcher"))

	m.toDriver().RetrieveIncoming()

	return true
}

func (m *cpMiddleware) findAvailableDispatcher() dispatching.Dispatcher {
	for _, d := range m.dispatchers {
		if !d.IsDispatching() {
			return d
		}
	}

	return nil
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

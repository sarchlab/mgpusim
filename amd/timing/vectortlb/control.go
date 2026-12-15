// Adapted from Akita mem/vm/tlb. Copyright (c) 2017 Yifan Sun. See LICENSE.

package vectortlb

import (
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
)

type ctrlMiddleware struct {
	comp *Comp
}

func (m *ctrlMiddleware) controlPort() messaging.Port {
	return m.comp.Ports.Control
}

func (m *ctrlMiddleware) topPort() messaging.Port {
	return m.comp.Ports.Top
}

func (m *ctrlMiddleware) bottomPort() messaging.Port {
	return m.comp.Ports.Bottom
}

func (m *ctrlMiddleware) Handle(_ timing.Event) bool {
	madeProgress := false
	madeProgress = m.completePendingDrain() || madeProgress
	// Control commands are processed serially: while an async verb (Drain) is
	// in progress, the next command is not accepted — it stays queued on the
	// Control port and is handled once the component settles.
	if m.comp.State.TLBState != tlbStateDrain {
		madeProgress = m.handleIncomingCommands() || madeProgress
	}
	return madeProgress
}

// completePendingDrain detects that the data-path middleware has
// finished draining (TLBState transitioned to pause) and sends the
// async Drain Rsp.
func (m *ctrlMiddleware) completePendingDrain() bool {
	state := &m.comp.State
	if !state.PendingDrainRsp {
		return false
	}
	if state.TLBState != tlbStatePause {
		return false
	}
	if !m.controlPort().CanSend() {
		return false
	}

	m.controlPort().Send(makeCtrlRsp(m.comp, memcontrolprotocol.CmdDrain,
		state.CurrentCmdSrc, state.CurrentCmdID, true, ""))
	state.PendingDrainRsp = false
	state.CurrentCmdID = 0
	state.CurrentCmdSrc = ""
	return true
}

func (m *ctrlMiddleware) handleIncomingCommands() bool {
	msg, ok := m.controlPort().PeekIncoming()
	if !ok {
		return false
	}
	_, ok = msg.Payload.(memcontrolprotocol.Req)
	ctrlReq := msg
	if !ok {
		// Drop unexpected message types so the Control port does not stall.
		m.controlPort().RetrieveIncoming()
		return true
	}

	switch ctrlReq.Payload.(memcontrolprotocol.Req).Command {
	case memcontrolprotocol.CmdEnable:
		return m.performCtrlEnable(ctrlReq)
	case memcontrolprotocol.CmdDrain:
		return m.performCtrlDrain(ctrlReq)
	case memcontrolprotocol.CmdPause:
		return m.performCtrlPause(ctrlReq)
	case memcontrolprotocol.CmdReset:
		return m.handleReset(ctrlReq)
	case memcontrolprotocol.CmdInvalidate:
		return m.handleInvalidate(ctrlReq)
	case memcontrolprotocol.CmdFlush:
		// A TLB holds no dirty data, so Flush is not meaningful; callers
		// drop entries with Invalidate instead.
		return m.handleUnsupported(ctrlReq)
	default:
		return m.handleUnsupported(ctrlReq)
	}
}

func (m *ctrlMiddleware) performCtrlEnable(msg messaging.Msg) bool {
	if !m.controlPort().CanSend() {
		return false
	}
	state := &m.comp.State
	state.TLBState = tlbStateEnable

	m.controlPort().Send(makeCtrlRsp(m.comp, memcontrolprotocol.CmdEnable,
		msg.Src, msg.ID, true, ""))
	m.controlPort().RetrieveIncoming()

	return true
}

func (m *ctrlMiddleware) performCtrlDrain(msg messaging.Msg) bool {
	state := &m.comp.State
	state.TLBState = tlbStateDrain
	state.PendingDrainRsp = true
	state.CurrentCmdID = msg.ID
	state.CurrentCmdSrc = msg.Src

	m.controlPort().RetrieveIncoming()

	return true
}

func (m *ctrlMiddleware) performCtrlPause(msg messaging.Msg) bool {
	if !m.controlPort().CanSend() {
		return false
	}
	state := &m.comp.State
	state.TLBState = tlbStatePause

	m.controlPort().Send(makeCtrlRsp(m.comp, memcontrolprotocol.CmdPause,
		msg.Src, msg.ID, true, ""))
	m.controlPort().RetrieveIncoming()

	return true
}

// handleInvalidate drops cached translations matching the request's
// address/PID filter (empty address list = all addresses, zero PID = all
// PIDs). Invalidate is a synchronous verb but is only legal once the TLB
// is paused or drained; issued while Enabled it is rejected.
func (m *ctrlMiddleware) handleInvalidate(msg messaging.Msg) bool {
	request := msg.Payload.(memcontrolprotocol.Req)
	if errStr := request.AddressingError(); errStr != "" {
		return m.reject(msg, errStr)
	}

	state := &m.comp.State
	// Invalidate is only legal once the TLB is fully paused. While it is
	// still draining, in-flight bottom responses can still be parsed into
	// the sets after the invalidate, so accept only the paused state.
	if state.TLBState != tlbStatePause {
		return m.rejectMustBePaused(msg)
	}
	if !m.controlPort().CanSend() {
		return false
	}

	m.invalidate(request)

	m.controlPort().Send(makeCtrlRsp(m.comp, memcontrolprotocol.CmdInvalidate,
		msg.Src, msg.ID, true, ""))
	m.controlPort().RetrieveIncoming()

	return true
}

// rejectMustBePaused responds that a conditional verb is illegal while the
// component is Enabled.
func (m *ctrlMiddleware) rejectMustBePaused(msg messaging.Msg) bool {
	return m.reject(msg, memcontrolprotocol.ErrMustBePausedOrDrained)
}

// reject answers the command with a failure.
func (m *ctrlMiddleware) reject(msg messaging.Msg, errStr string) bool {
	if !m.controlPort().CanSend() {
		return false
	}
	m.controlPort().Send(makeCtrlRsp(m.comp, msg.Payload.(memcontrolprotocol.Req).Command,
		msg.Src, msg.ID, false, errStr))
	m.controlPort().RetrieveIncoming()
	return true
}

func (m *ctrlMiddleware) invalidate(r memcontrolprotocol.Req) {
	for i := range m.comp.State.Sets {
		set := &m.comp.State.Sets[i]
		for j := range set.Blocks {
			page := &set.Blocks[j].Page
			if page.Valid && matches(r, *page, m.comp.Spec.Log2PageSize) {
				page.Valid = false
			}
		}
	}
}

// CmdInvalidate accepts a half-open range, a list of addresses or all pages.
// Validation precedes this check, including the exclusive end at a page edge.
func matches(r memcontrolprotocol.Req, p vm.Page, bits uint64) bool {
	if r.PID != 0 && p.PID != r.PID {
		return false
	}
	if r.HasRange {
		first, last := r.Range.Bounds(bits)
		return first <= p.VAddr && p.VAddr <= last
	}
	for _, a := range r.Addresses {
		if a>>bits == p.VAddr>>bits {
			return true
		}
	}
	return len(r.Addresses) == 0
}

func (m *ctrlMiddleware) handleReset(msg messaging.Msg) bool {
	if !m.controlPort().CanSend() {
		return false
	}

	m.controlPort().Send(makeCtrlRsp(m.comp, memcontrolprotocol.CmdReset,
		msg.Src, msg.ID, true, ""))

	state := &m.comp.State
	state.TLBState = tlbStateEnable
	state.PendingDrainRsp = false
	state.CurrentCmdID = 0
	state.CurrentCmdSrc = ""

	// Reset is a hard reset to the freshly-built shape: discard in-flight
	// misses, the cached translations, and any staged pipeline work. End their
	// open tracing tasks first so the dropped work leaves none unended.
	m.endInflightTasks()
	state.NextMiss, state.ReplayAt, state.WaitingForFill = 0, 0, false
	state.MSHREntries = nil
	state.HasRespondingMSHR = false
	state.RespondingMSHRData = mshrEntryState{}

	spec := m.comp.Spec
	state.Sets = initSets(spec.NumSets, spec.NumWays)
	state.Pipeline.Clear()
	state.BufferItems.Clear()

	for {
		if _, ok := m.topPort().PeekIncoming(); !ok {
			break
		}
		m.topPort().RetrieveIncoming()
	}
	for {
		if _, ok := m.bottomPort().PeekIncoming(); !ok {
			break
		}
		m.bottomPort().RetrieveIncoming()
	}

	m.controlPort().RetrieveIncoming()
	return true
}

// Reset closes the tasks of outstanding walks, staged replies and lookups.
func (m *ctrlMiddleware) endInflightTasks() {
	state := &m.comp.State
	for i := range state.MSHREntries {
		e := &state.MSHREntries[i]
		m.comp.TaskTracker().EndReqIn(e.Request.RecvTaskID)
		m.comp.TaskTracker().EndReqOut(e.SendTaskID)
	}
	if state.HasRespondingMSHR {
		m.comp.TaskTracker().EndReqIn(state.RespondingMSHRData.Request.RecvTaskID)
	}

	for _, stage := range state.Pipeline.Stages() {
		m.endPipelineItemTasks(stage.Item)
	}

	for _, item := range state.BufferItems.Elements() {
		m.endPipelineItemTasks(item)
	}
}

func (m *ctrlMiddleware) endPipelineItemTasks(item pipelineTLBReqState) {
	m.comp.TaskTracker().EndReqIn(item.RecvTaskID)

	if item.PipelineTaskID != 0 {
		m.comp.TaskTracker().EndTask(item.PipelineTaskID)
	}
}

func (m *ctrlMiddleware) handleUnsupported(msg messaging.Msg) bool {
	if !m.controlPort().CanSend() {
		return false
	}
	m.controlPort().Send(makeCtrlRsp(m.comp, msg.Payload.(memcontrolprotocol.Req).Command,
		msg.Src, msg.ID, false, memcontrolprotocol.ErrUnsupported))
	m.controlPort().RetrieveIncoming()
	return true
}

func makeCtrlRsp(
	c *Comp,
	cmd memcontrolprotocol.Command,
	dst messaging.RemotePort,
	rspTo uint64,
	success bool,
	errStr string,
) messaging.Msg {
	rsp := messaging.Msg{Payload: memcontrolprotocol.Rsp{
		Command: cmd,
		Success: success,
		Error:   errStr,
	},
		ID:    c.NewID(),
		Src:   c.Ports.Control.AsRemote(),
		Dst:   dst,
		RspTo: rspTo,
	}

	return rsp
}

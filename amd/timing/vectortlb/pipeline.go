// Adapted from Akita mem/vm/tlb. Copyright (c) 2017 Yifan Sun. See LICENSE.

package vectortlb

import (
	"github.com/sarchlab/akita/v5/mem/mshr"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
)

type tlbMiddleware struct {
	comp *Comp
}

func (m *tlbMiddleware) topPort() messaging.Port {
	return m.comp.Ports.Top
}

func (m *tlbMiddleware) bottomPort() messaging.Port {
	return m.comp.Ports.Bottom
}

// Handle runs one cycle of the TLB unless it is paused. When the cycle makes no
// progress, the TLB sleeps until a pipeline item is due.
func (m *tlbMiddleware) Handle(_ timing.Event) bool {
	madeProgress := false
	next := &m.comp.State

	// The tick that observes a pause does no pipeline work, and the tick that
	// observes its end is the first cycle of pipeline work after it.
	if next.TLBState == tlbStatePause {
		next.Pipeline.Pause()
		return false
	}
	next.Pipeline.Resume()

	if next.TLBState == tlbStateDrain {
		madeProgress = m.handleDrain() || madeProgress
	} else {
		madeProgress = m.handleEnable() || madeProgress
	}

	// A drain that finishes in this tick has already moved the pipeline, so
	// pipeline time stops here. The drain response goes out on the next tick.
	if next.TLBState == tlbStatePause {
		next.Pipeline.Pause()
		return madeProgress || next.PendingDrainRsp
	}

	if !madeProgress {
		if due, ok := next.Pipeline.NextReadyTime(); ok {
			m.comp.TickAt(due)
		}
	}

	return madeProgress
}

func (m *tlbMiddleware) processPipeline() bool {
	madeProgress := false

	madeProgress = m.extractFromPipeline() || madeProgress
	madeProgress = m.tickPipeline() || madeProgress
	madeProgress = m.insertIntoPipeline() || madeProgress

	return madeProgress
}

func (m *tlbMiddleware) tickPipeline() bool {
	next := &m.comp.State
	return next.Pipeline.DrainReady(&next.BufferItems)
}

func (m *tlbMiddleware) insertIntoPipeline() bool {
	madeProgress := false
	spec := m.comp.Spec
	next := &m.comp.State

	for i := 0; i < spec.NumReqPerCycle; i++ {
		// Check for a head message before testing pipeline capacity. The port
		// attributes the admission milestone to its own head task.
		_, ok := m.topPort().PeekIncoming()
		if !ok {
			break
		}

		bypass := spec.Latency == 0
		if bypass && !next.BufferItems.CanPush() || !bypass && !next.Pipeline.CanPush() {
			break
		}

		// A pipeline slot is free: the hardware-resource wait the request spent at
		// the head of the Top buffer is over. This admission wait belongs to the
		// incoming-buffer task; req_in (opened at retrieve, below) covers only the
		// processing that follows.
		m.topPort().AddIncomingMilestone(tasks.Reason(tasks.MilestoneKindHardwareResource, m.comp.Name()+".pipeline"))

		msgI, _ := m.topPort().RetrieveIncoming()
		msg := msgI

		// Admit the request: open req_in at retrieve, then open the pipeline
		// subtask as a child of req_in so the pipeline latency is attributed
		// rather than left as a gap between the buffer task and the post-lookup
		// milestones.
		recvTaskID := m.comp.TaskTracker().StartReqIn(m.comp, msg)

		pid := m.comp.TaskTracker().StartTask(m.comp, tasks.StartInfo{
			ParentID: recvTaskID,
			Kind:     tasks.KindPipeline,
			What:     m.comp.Name() + ".pipeline",
		})

		// Each stage takes one cycle, so a request spends spec.Latency
		// cycles in the pipeline and a new request can enter every cycle.
		item := pipelineTLBReqState{
			Msg: msg, RecvTaskID: recvTaskID, PipelineTaskID: pid, AdmittedAt: m.comp.CurrentTime(),
		}
		if bypass {
			next.BufferItems.Push(item)
		} else {
			next.Pipeline.Push(item)
		}

		madeProgress = true
	}

	return madeProgress
}

func (m *tlbMiddleware) extractFromPipeline() bool {
	madeProgress := false
	spec := m.comp.Spec
	next := &m.comp.State

	width := spec.LookupWidth
	if width == 0 {
		width = spec.NumReqPerCycle
	}
	// One resident translation can serve adjacent requests in the same
	// input group. Keep this result local to the current lookup cycle.
	var hit vm.Page
	var admittedAt timing.VTimeInPicoSec
	for next.BufferItems.Size() > 0 {
		item, _ := next.BufferItems.Peek()
		req := item.Msg.Payload.(addrtransprotocol.Req)
		share := hit.Valid && admittedAt == item.AdmittedAt && hit.PID == req.PID && hit.VAddr == req.VAddr
		if !share && width == 0 {
			break
		}

		// The pipeline traversal is done; the request is now being looked up.
		// Mark that interval as work (not a blocking reason) before lookup, so
		// it is not absorbed by a same-tick MSHR/hit milestone emitted inside
		// lookup. Re-emitted on lookup retries; the (Kind, What) dedup keeps the
		// first.
		m.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: item.RecvTaskID,
			Kind:   tasks.MilestoneKindWork,
			What:   m.comp.Name() + ".pipeline",
		})

		var ok bool
		if share {
			ok = m.replyHit(item, hit)
		} else {
			hit, ok = m.lookup(item)
			admittedAt = item.AdmittedAt
			width--
		}
		if !ok {
			break
		}
		next.BufferItems.Pop()
		m.comp.TaskTracker().EndTask(item.PipelineTaskID)
		madeProgress = true
	}

	return madeProgress
}

// One fill can be staged for an upstream response. A consumed response
// frees its slot for the next fill in the same cycle.
func (m *tlbMiddleware) processResponses() bool {
	progress := m.respondMSHREntry()
	// Discard stale pre-reset responses up to the incoming port width.
	for range m.comp.Spec.NumReqPerCycle {
		if !m.parseBottom() {
			break
		}
		progress = true
	}
	return progress
}

func (m *tlbMiddleware) handleEnable() bool {
	madeProgress := m.processResponses()
	madeProgress = m.processPipeline() || madeProgress

	return madeProgress
}

func (m *tlbMiddleware) handleDrain() bool {
	madeProgress := m.processResponses()

	// Draining advances in-flight pipeline work but admits no new Top
	// requests (insertIntoPipeline), per the protocol's "Drain stops
	// accepting new traffic"; queued requests resume after Enable.
	madeProgress = m.extractFromPipeline() || madeProgress
	madeProgress = m.tickPipeline() || madeProgress

	next := &m.comp.State
	// Stay draining until the last fetched page has also been responded to
	// the top. parseBottom stages that response in RespondingMSHRData (and
	// empties MSHREntries) before respondMSHREntry can drain it, so pausing
	// on an empty MSHR alone would strand the final translation response.
	if mshr.IsEmpty(next.MSHREntries) && !next.HasRespondingMSHR {
		_, hasBottom := m.bottomPort().PeekIncoming()
		if !hasBottom {
			next.TLBState = tlbStatePause
		}
	}

	return madeProgress
}

func (m *tlbMiddleware) respondMSHREntry() bool {
	next := &m.comp.State
	if !next.HasRespondingMSHR {
		return false
	}
	if !m.topPort().CanSend() {
		return false
	}

	mshrEntry := &next.RespondingMSHRData
	page := mshrEntry.Page
	req := mshrEntry.Request
	reqMsg := req.Msg
	rspToTop := messaging.Msg{Payload: addrtransprotocol.Rsp{
		Page:  page,
		Fault: mshrEntry.Fault,
	},
		ID:    m.comp.NewID(),
		Src:   m.topPort().AsRemote(),
		Dst:   reqMsg.Src,
		RspTo: reqMsg.ID,
	}

	m.topPort().Send(rspToTop)

	m.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: req.RecvTaskID,
		Kind:   tasks.MilestoneKindNetworkBusy,
		What:   m.topPort().Name(),
	})

	next.HasRespondingMSHR = false
	next.RespondingMSHRData = mshrEntryState{}

	m.comp.TaskTracker().EndReqIn(req.RecvTaskID)

	return true
}

func (m *tlbMiddleware) lookup(item pipelineTLBReqState) (vm.Page, bool) {
	msg := item.Msg
	request := msg.Payload.(addrtransprotocol.Req)

	spec := m.comp.Spec
	next := &m.comp.State

	if mshr.IsPresent(next.MSHREntries, request.PID, request.VAddr) {
		next.WaitingForFill = spec.ReplayLatency > 0
		return vm.Page{}, false
	}

	if next.WaitingForFill {
		next.WaitingForFill = false
		next.ReplayAt = m.comp.CurrentTime() + timing.VTimeInPicoSec(spec.ReplayLatency)*spec.Freq.Period()
	}
	if m.waitUntil(next.ReplayAt) {
		return vm.Page{}, false
	}

	setID := vAddrToSetID(request.VAddr, spec)
	wayID, page, setFound := setLookup(&next.Sets[setID], request.PID, request.VAddr)

	if setFound && page.Valid {
		if !m.replyHit(item, page) {
			return vm.Page{}, false
		}
		setVisit(&next.Sets[setID], wayID)
		return page, true
	}
	return vm.Page{}, m.handleTranslationMiss(item)
}

func (m *tlbMiddleware) replyHit(item pipelineTLBReqState, page vm.Page) bool {
	if !m.sendRspToTop(item, page) {
		return false
	}

	m.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: item.RecvTaskID,
		Kind:   tasks.MilestoneKindData,
		What:   m.comp.Name() + ".Sets",
	})

	m.comp.TaskTracker().AddTag(tasks.Tag{
		TaskID: item.RecvTaskID,
		What:   "hit",
	})
	m.comp.TaskTracker().EndReqIn(item.RecvTaskID)

	return true
}

func (m *tlbMiddleware) handleTranslationMiss(item pipelineTLBReqState) bool {
	next := &m.comp.State
	spec := m.comp.Spec

	if mshr.IsFull(next.MSHREntries, spec.NumMSHREntries) || m.waitUntil(next.NextMiss) {
		return false
	}

	m.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: item.RecvTaskID,
		Kind:   tasks.MilestoneKindHardwareResource,
		What:   m.comp.Name() + ".MSHR",
	})

	if !m.fetchBottom(item) {
		return false
	}
	if spec.MissIssueInterval > 0 {
		next.NextMiss = m.comp.CurrentTime() + timing.VTimeInPicoSec(spec.MissIssueInterval)*spec.Freq.Period()
	}
	r := item.Msg.Payload.(addrtransprotocol.Req)
	set := &next.Sets[vAddrToSetID(r.VAddr, spec)]
	// The MSHR recognizes repeats. An invalid tag records the reservation
	// without exposing an untranslated physical address.
	reserve(set, vm.Page{PID: r.PID, VAddr: r.VAddr})
	m.comp.TaskTracker().AddTag(tasks.Tag{TaskID: item.RecvTaskID, What: "miss"})
	return true
}

func (m *tlbMiddleware) waitUntil(due timing.VTimeInPicoSec) bool {
	if due == 0 || m.comp.CurrentTime() >= due {
		return false
	}
	m.comp.TickAt(due)
	return true
}

func reserve(set *setState, page vm.Page) {
	way, ok := set.LRU.Evict()
	if !ok {
		panic("failed to evict")
	}
	setUpdate(set, way, page)
	setVisit(set, way)
}

func vAddrToSetID(vAddr uint64, spec Spec) (setID int) {
	return int(vAddr / spec.pageSize() % uint64(spec.NumSets))
}

func (m *tlbMiddleware) sendRspToTop(
	item pipelineTLBReqState,
	page vm.Page,
) bool {
	msg := item.Msg
	rsp := messaging.Msg{Payload: addrtransprotocol.Rsp{
		Page: page,
	},
		ID:    m.comp.NewID(),
		Src:   m.topPort().AsRemote(),
		Dst:   msg.Src,
		RspTo: msg.ID,
	}

	if !m.topPort().CanSend() {
		return false
	}

	m.topPort().Send(rsp)
	m.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: item.RecvTaskID,
		Kind:   tasks.MilestoneKindNetworkBusy,
		What:   m.topPort().Name(),
	})
	return true
}

func (m *tlbMiddleware) fetchBottom(item pipelineTLBReqState) bool {
	msg := item.Msg
	request := msg.Payload.(addrtransprotocol.Req)

	spec := m.comp.Spec

	fetchBottom := messaging.Msg{Payload: addrtransprotocol.Req{
		PID:      request.PID,
		VAddr:    request.VAddr,
		DeviceID: request.DeviceID},
		ID:  m.comp.NewID(),
		Src: m.bottomPort().AsRemote(),
		Dst: spec.Bottom.Find(request.VAddr),
	}

	if !m.bottomPort().CanSend() {
		return false
	}

	sendTaskID := m.comp.TaskTracker().StartReqOut(m.comp, fetchBottom, item.RecvTaskID)
	m.bottomPort().Send(fetchBottom)

	m.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: item.RecvTaskID,
		Kind:   tasks.MilestoneKindNetworkBusy,
		What:   m.bottomPort().Name(),
	})

	next := &m.comp.State
	next.MSHREntries = append(next.MSHREntries, mshrEntryState{
		PID: request.PID, VAddr: request.VAddr, Request: item,
		FetchID: fetchBottom.ID, SendTaskID: sendTaskID,
	})

	return true
}

func (m *tlbMiddleware) parseBottom() bool {
	next := &m.comp.State
	if next.HasRespondingMSHR {
		return false
	}
	itemI, ok := m.bottomPort().PeekIncoming()
	if !ok {
		return false
	}

	item := itemI
	spec := m.comp.Spec
	content := item.Payload.(addrtransprotocol.Rsp)
	page := content.Page

	mshrIdx, found := mshr.Find(next.MSHREntries, page.PID, page.VAddr)
	if !found || next.MSHREntries[mshrIdx].FetchID != item.RspTo {
		// Either no request is outstanding for this page, or this is a stale
		// response whose request was discarded by a Reset (the current MSHR
		// entry, if any, belongs to a newer request). Correlating by the
		// outstanding request's ID keeps a stale pre-reset translation from
		// filling the reset TLB and satisfying a fresh request.
		m.bottomPort().RetrieveIncoming()
		return true
	}

	entry := next.MSHREntries[mshrIdx]
	m.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: entry.Request.RecvTaskID, Kind: tasks.MilestoneKindTranslation, What: "translation",
	})
	// A fault leaves the reservation invalid. A displaced reservation
	// still replies to its requester without replacing the newer mapping.
	if !content.Fault {
		set := &next.Sets[vAddrToSetID(page.VAddr, spec)]
		if way, _, ok := setLookup(set, page.PID, page.VAddr); ok {
			// No second LRU visit. Preserve the order established at issue.
			setUpdate(set, way, page)
		}
	}

	next.HasRespondingMSHR = true
	next.RespondingMSHRData = entry
	next.RespondingMSHRData.Page = page
	next.RespondingMSHRData.Fault = content.Fault

	next.MSHREntries = mshr.Remove(next.MSHREntries, page.PID, page.VAddr)
	m.bottomPort().RetrieveIncoming()
	m.comp.TaskTracker().EndReqOut(entry.SendTaskID)

	return true
}

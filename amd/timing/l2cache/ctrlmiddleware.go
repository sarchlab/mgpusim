package l2cache

import (
	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// ctrlMiddleware coordinates control commands, including filtered maintenance
// while running. The flusher handles paused Flush.
type ctrlMiddleware struct {
	pipeline *pipelineMW
}

// ctrlPort returns the Control port.
func (m *ctrlMiddleware) ctrlPort() messaging.Port {
	return m.pipeline.comp.Ports.Control
}

// Handle finalizes a pending Drain and handles the next control command.
func (m *ctrlMiddleware) Handle(_ timing.Event) bool {
	madeProgress := false
	madeProgress = m.completePendingDrain() || madeProgress
	// A queued control command waits for any earlier maintenance ACK and for
	// requests held by that command to re-enter the directory input.
	next := &m.pipeline.comp.State
	if next.Maintenance.Command != 0 {
		return m.advanceMaintenance()
	}
	if len(next.Maintenance.Deferred) > 0 {
		return false
	}
	if cacheState(next.CacheState) != cacheStateDraining &&
		!next.HasProcessingFlush {
		madeProgress = m.handleIncoming() || madeProgress
	}
	return madeProgress
}

// completePendingDrain finalizes a pending Drain once no transactions
// and no MSHR-stage work remain.
func (m *ctrlMiddleware) completePendingDrain() bool {
	next := &m.pipeline.comp.State
	if cacheState(next.CacheState) != cacheStateDraining {
		return false
	}

	if !cacheIsQuiescent(next) {
		return false
	}

	if !m.ctrlPort().CanSend() {
		return false
	}

	m.ctrlPort().Send(makeCtrlRsp(m.pipeline.comp, memcontrolprotocol.CmdDrain,
		next.CurrentCmdSrc, next.CurrentCmdID, true, ""))
	next.CacheState = int(cacheStatePaused)
	next.CurrentCmdID = 0
	next.CurrentCmdSrc = ""
	return true
}

func cacheIsQuiescent(state *state) bool {
	// Completed transactions are only marked Removed (the slice is compacted
	// at Reset, not on each completion), so quiescence means no transaction
	// is still live, not that the slice is empty.
	for i := range state.Transactions {
		if !state.Transactions[i].Removed {
			return false
		}
	}
	// The requester can retire before the dirty victim it displaced
	// reaches lower memory. Its slot then remains owned by the eviction.
	if state.WriteBufferBuf.Size() > 0 || len(state.PendingEvictionIndices) > 0 ||
		len(state.InflightEvictionIndices) > 0 {
		return false
	}
	for _, c := range state.BankInflightTransCounts {
		if c > 0 {
			return false
		}
	}
	for _, c := range state.BankDownwardInflightTransCounts {
		if c > 0 {
			return false
		}
	}
	return true
}

func (m *ctrlMiddleware) handleIncoming() bool {
	msg, ok := m.ctrlPort().PeekIncoming()
	if !ok {
		return false
	}
	command, ok := msg.Payload.(memcontrolprotocol.Req)
	req := msg
	if !ok {
		return false
	}

	switch command.Command {
	case memcontrolprotocol.CmdPause:
		return m.handlePause(req)
	case memcontrolprotocol.CmdDrain:
		return m.handleDrain(req)
	case memcontrolprotocol.CmdEnable:
		return m.handleEnable(req)
	case memcontrolprotocol.CmdReset:
		return m.handleReset(req)
	case memcontrolprotocol.CmdFlush:
		if errStr := command.AddressingError(); errStr != "" {
			return m.reject(req, errStr)
		}
		if cacheState(m.pipeline.comp.State.CacheState) == cacheStateRunning && command.HasAddressFilter() {
			return m.startMaintenance(req)
		}
		// Paused flushes are owned by the flusher.
		return false
	case memcontrolprotocol.CmdInvalidate:
		return m.handleInvalidate(req)
	default:
		return m.handleUnsupported(req)
	}
}

// handleInvalidate drops cached blocks matching the request's
// address/PID filter (empty address list = all addresses, zero PID = all
// PIDs) WITHOUT writeback: matched blocks are marked invalid even if
// dirty. Per the resolved protocol decision, Invalidate discards dirty
// data silently; a caller that wants to keep it must Flush first.
// A running cache schedules address-filtered maintenance through the directory.
// A paused cache applies its filter synchronously.
func (m *ctrlMiddleware) handleInvalidate(req messaging.Msg) bool {
	request := req.Payload.(memcontrolprotocol.Req)
	if errStr := request.AddressingError(); errStr != "" {
		return m.reject(req, errStr)
	}

	next := &m.pipeline.comp.State
	if cacheState(next.CacheState) == cacheStateRunning && request.HasAddressFilter() {
		return m.startMaintenance(req)
	}
	if cacheState(next.CacheState) != cacheStatePaused {
		return m.rejectMustBePaused(req)
	}
	if !m.ctrlPort().CanSend() {
		return false
	}

	spec := m.pipeline.comp.Spec
	filter := newAddressFilter(request.Addresses, request.HasRange, request.Range, spec.Log2BlockSize)
	invalidateBlocks(next, filter, request.PID)

	m.ctrlPort().Send(makeCtrlRsp(m.pipeline.comp, memcontrolprotocol.CmdInvalidate,
		req.Src, req.ID, true, ""))
	m.ctrlPort().RetrieveIncoming()
	return true
}

// rejectMustBePaused responds that a conditional verb is illegal while
// the cache is Running (Enabled).
func (m *ctrlMiddleware) rejectMustBePaused(req messaging.Msg) bool {
	return m.reject(req, memcontrolprotocol.ErrMustBePausedOrDrained)
}

// reject answers the command with a failure.
func (m *ctrlMiddleware) reject(req messaging.Msg, errStr string) bool {
	if !m.ctrlPort().CanSend() {
		return false
	}
	m.ctrlPort().Send(makeCtrlRsp(m.pipeline.comp, req.Payload.(memcontrolprotocol.Req).Command,
		req.Src, req.ID, false, errStr))
	m.ctrlPort().RetrieveIncoming()
	return true
}

// invalidateBlocks marks every valid directory block matching the filter
// invalid and clean. A zero PID matches every PID. The filter selects the
// cache lines of the requested addresses or range, or every line.
func invalidateBlocks(
	state *state,
	filter addressFilter,
	pid vm.PID,
) {
	for si := range state.DirectoryState.Sets {
		set := &state.DirectoryState.Sets[si]
		for wi := range set.Blocks {
			block := &set.Blocks[wi]
			if !block.IsValid {
				continue
			}
			if pid != 0 && vm.PID(block.PID) != pid {
				continue
			}
			if !filter.Matches(block.Tag) {
				continue
			}

			block.IsValid = false
			block.IsDirty = false
			block.DirtyMask = nil
		}
	}
}

func (m *ctrlMiddleware) handlePause(req messaging.Msg) bool {
	if !m.ctrlPort().CanSend() {
		return false
	}
	next := &m.pipeline.comp.State
	next.CacheState = int(cacheStatePaused)
	m.ctrlPort().Send(makeCtrlRsp(m.pipeline.comp, memcontrolprotocol.CmdPause,
		req.Src, req.ID, true, ""))
	m.ctrlPort().RetrieveIncoming()
	return true
}

func (m *ctrlMiddleware) handleDrain(req messaging.Msg) bool {
	next := &m.pipeline.comp.State
	next.CacheState = int(cacheStateDraining)
	next.CurrentCmdID = req.ID
	next.CurrentCmdSrc = req.Src
	m.ctrlPort().RetrieveIncoming()
	return true
}

func (m *ctrlMiddleware) handleEnable(req messaging.Msg) bool {
	if !m.ctrlPort().CanSend() {
		return false
	}
	// Enable resumes from Paused; it must not discard traffic queued while
	// paused (e.g. bottom responses for frozen in-flight transactions),
	// which the pipeline processes once it runs again.
	m.pipeline.comp.State.CacheState = int(cacheStateRunning)
	m.ctrlPort().Send(makeCtrlRsp(m.pipeline.comp, memcontrolprotocol.CmdEnable,
		req.Src, req.ID, true, ""))
	m.ctrlPort().RetrieveIncoming()
	return true
}

// handleReset wipes the cache back to a freshly-built shape: empty
// directory, empty MSHR, empty buffers, empty in-flight transactions,
// empty port queues. No writeback happens — dirty data is discarded
// per the resolved-decision policy ("Invalidate-on-dirty: drop
// silently" generalized to Reset).
func (m *ctrlMiddleware) handleReset(req messaging.Msg) bool {
	if !m.ctrlPort().CanSend() {
		return false
	}

	next := &m.pipeline.comp.State
	spec := m.pipeline.comp.Spec
	blockSize := 1 << spec.Log2BlockSize
	clear(next.WriteHits)
	cache.DirectoryReset(
		&next.DirectoryState, spec.NumSets, spec.NumWays, blockSize)
	next.MSHRState = cache.MSHRState{}
	m.endInflightTasks()
	next.Transactions = nil
	next.EvictingList = map[uint64]bool{}

	clearCachePipelinesAndBuffers(next)

	next.FlusherBlockToEvictRefs = nil
	next.HasProcessingFlush = false
	next.ProcessingFlush = flushReqState{}
	next.CurrentCmdID = 0
	next.CurrentCmdSrc = ""
	next.CacheState = int(cacheStateRunning)

	clearPort(m.pipeline.topPort())
	clearPort(m.pipeline.bottomPort())

	m.ctrlPort().Send(makeCtrlRsp(m.pipeline.comp, memcontrolprotocol.CmdReset,
		req.Src, req.ID, true, ""))
	m.ctrlPort().RetrieveIncoming()
	return true
}

// endInflightTasks ends each live task before discarding its state. Removed
// transactions have completed req_in but can still own an eviction req_out.
// Flush eviction transactions borrow their parent's receive ID; ProcessingFlush
// owns that task and ends it once, independently of how many blocks it evicts.
func (m *ctrlMiddleware) endInflightTasks() {
	comp := m.pipeline.comp
	comp.TaskTracker().EndReqIn(comp.State.ProcessingFlush.RecvTaskID)

	for i := range comp.State.Transactions {
		trans := &comp.State.Transactions[i]

		if !trans.Removed && (trans.HasRead || trans.HasWrite) {
			comp.TaskTracker().EndReqIn(trans.RecvTaskID)
		}

		if trans.HasFetchReadReq {
			comp.TaskTracker().EndReqOut(trans.FetchTaskID)
		}

		if trans.HasEvictionWriteReq {
			comp.TaskTracker().EndReqOut(trans.EvictionTaskID)
		}

		if trans.DirPipelinePID != 0 {
			comp.TaskTracker().EndTask(trans.DirPipelinePID)
		}

		if trans.BankPID != 0 {
			comp.TaskTracker().EndTask(trans.BankPID)
		}
	}
}

// clearCachePipelinesAndBuffers empties every stage buffer, pipeline, and
// per-bank in-flight counter, and clears the MSHR/write-buffer stage
// bookkeeping. It does not touch the directory, MSHR contents, or the
// transaction table.
func clearCachePipelinesAndBuffers(next *state) {
	next.DirStageBuf.Clear()
	for i := range next.DirToBankBufs {
		next.DirToBankBufs[i].Clear()
	}
	for i := range next.WriteBufferToBankBufs {
		next.WriteBufferToBankBufs[i].Clear()
	}
	next.MSHRStageBuf.Clear()
	next.WriteBufferBuf.Clear()
	next.DirPipeline.Clear()
	next.DirPostPipelineBuf.Clear()
	for i := range next.BankPipelines {
		next.BankPipelines[i].Clear()
	}
	for i := range next.BankPostPipelineBufs {
		next.BankPostPipelineBufs[i].Clear()
	}
	for i := range next.BankInflightTransCounts {
		next.BankInflightTransCounts[i] = 0
	}
	for i := range next.BankDownwardInflightTransCounts {
		next.BankDownwardInflightTransCounts[i] = 0
	}
	next.PendingEvictionIndices = nil
	next.InflightFetchIndices = nil
	next.InflightEvictionIndices = nil
	next.HasProcessingMSHREntry = false
	next.ProcessingMSHREntryIdx = 0
}

func (m *ctrlMiddleware) handleUnsupported(req messaging.Msg) bool {
	if !m.ctrlPort().CanSend() {
		return false
	}
	m.ctrlPort().Send(makeCtrlRsp(m.pipeline.comp, req.Payload.(memcontrolprotocol.Req).Command,
		req.Src, req.ID, false, memcontrolprotocol.ErrUnsupported))
	m.ctrlPort().RetrieveIncoming()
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

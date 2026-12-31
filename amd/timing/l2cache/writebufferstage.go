package l2cache

import (
	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"

	"github.com/sarchlab/akita/v5/sim/tasks"
)

type writeBufferStage struct {
	cache *pipelineMW
}

func (wb *writeBufferStage) Tick() bool {
	madeProgress := false

	madeProgress = wb.write() || madeProgress
	madeProgress = wb.processReturnRsp() || madeProgress
	madeProgress = wb.processNewTransaction() || madeProgress

	return madeProgress
}

func (wb *writeBufferStage) processNewTransaction() bool {
	next := &wb.cache.comp.State
	wbBuf := &next.WriteBufferBuf

	if wbBuf.Size() == 0 {
		return false
	}

	transIdx, _ := wbBuf.Peek()
	trans := &next.Transactions[transIdx]

	switch trans.Action {
	case writeBufferFetch:
		return wb.processWriteBufferFetch(transIdx, trans)
	case writeBufferEvictAndWrite:
		return wb.processWriteBufferEvictAndWrite(transIdx, trans)
	case writeBufferEvictAndFetch:
		return wb.processWriteBufferFetchAndEvict(transIdx, trans)
	case writeBufferFlush:
		return wb.processWriteBufferFlush(transIdx, trans, true)
	default:
		panic("unknown transaction action")
	}
}

func (wb *writeBufferStage) processWriteBufferFetch(
	transIdx int,
	trans *transactionState,
) bool {
	if wb.findDataLocally(trans) {
		return wb.sendFetchedDataToBank(transIdx, trans)
	}

	return wb.fetchFromBottom(transIdx, trans)
}

func (wb *writeBufferStage) findDataLocally(trans *transactionState) bool {
	next := &wb.cache.comp.State

	for _, eIdx := range next.InflightEvictionIndices {
		e := &next.Transactions[eIdx]
		if e.EvictingPID == trans.FetchPID && e.EvictingAddr == trans.FetchAddress {
			trans.FetchedData = e.EvictingData
			return true
		}
	}

	for _, eIdx := range next.PendingEvictionIndices {
		e := &next.Transactions[eIdx]
		if e.EvictingPID == trans.FetchPID && e.EvictingAddr == trans.FetchAddress {
			trans.FetchedData = e.EvictingData
			return true
		}
	}

	return false
}

func (wb *writeBufferStage) sendFetchedDataToBank(
	transIdx int,
	trans *transactionState,
) bool {
	spec := wb.cache.comp.Spec
	next := &wb.cache.comp.State
	bankNum := bankID(trans.BlockSetID, trans.BlockWayID,
		spec.NumWays,
		len(next.WriteBufferToBankBufs))
	bankBuf := &next.WriteBufferToBankBufs[bankNum]

	if !bankBuf.CanPush() {
		trans.FetchedData = nil
		return false
	}

	if !trans.HasMSHREntry {
		panic("sendFetchedDataToBank without MSHR entry")
	}

	mshrIdx := wb.lookupMSHRIndex(trans)
	mshrEntry := &next.MSHRState.Entries[mshrIdx]
	mshrEntry.Data = trans.FetchedData
	trans.Action = bankWriteFetched
	wb.combineData(mshrIdx)

	// Resolve MSHR transaction pointers before removal
	trans.MSHRData = make([]byte, len(mshrEntry.Data))
	copy(trans.MSHRData, mshrEntry.Data)
	trans.MSHRTransactionIndices = wb.resolveEntryTransactionIndices(mshrEntry)

	cache.MSHRRemove(&next.MSHRState,
		vm.PID(mshrEntry.PID), mshrEntry.Address)

	bankBuf.Push(transIdx)

	next.WriteBufferBuf.Pop()

	return true
}

func (wb *writeBufferStage) fetchFromBottom(
	transIdx int,
	trans *transactionState,
) bool {
	next := &wb.cache.comp.State

	if wb.tooManyInflightFetches() {
		return false
	}

	if !wb.cache.bottomPort().CanSend() {
		return false
	}

	spec := wb.cache.comp.Spec
	lowModulePort := wb.cache.findPort(trans.FetchAddress)
	read := messaging.Msg{Payload: memprotocol.ReadReq{
		PID:            trans.FetchPID,
		NonTemporal:    trans.ReadNonTemporal,
		Address:        trans.FetchAddress,
		AccessByteSize: 1 << spec.Log2BlockSize},
		ID:  wb.cache.comp.NewID(),
		Src: wb.cache.bottomPort().AsRemote(),
		Dst: lowModulePort,

		TrafficBytes: 12,
	}

	trans.FetchTaskID = wb.cache.comp.TaskTracker().StartReqOut(wb.cache.comp, read, trans.RecvTaskID)
	wb.cache.bottomPort().Send(read)

	trans.HasFetchReadReq = true
	trans.FetchReadReqMeta = read
	next.InflightFetchIndices = append(next.InflightFetchIndices, transIdx)

	next.WriteBufferBuf.Pop()

	return true
}

func (wb *writeBufferStage) processWriteBufferEvictAndWrite(
	transIdx int,
	trans *transactionState,
) bool {
	if wb.writeBufferFull() {
		return false
	}

	spec := wb.cache.comp.Spec
	next := &wb.cache.comp.State
	bankNum := bankID(
		trans.BlockSetID, trans.BlockWayID,
		spec.NumWays,
		len(next.WriteBufferToBankBufs),
	)
	bankBuf := &next.WriteBufferToBankBufs[bankNum]

	if !bankBuf.CanPush() {
		return false
	}

	trans.Action = bankWriteHit
	bankBuf.Push(transIdx)

	next.PendingEvictionIndices = append(next.PendingEvictionIndices, transIdx)
	next.WriteBufferBuf.Pop()

	return true
}

func (wb *writeBufferStage) processWriteBufferFetchAndEvict(
	transIdx int,
	trans *transactionState,
) bool {
	ok := wb.processWriteBufferFlush(transIdx, trans, false)
	if ok {
		trans.Action = writeBufferFetch
		return true
	}

	return false
}

func (wb *writeBufferStage) processWriteBufferFlush(
	transIdx int,
	trans *transactionState,
	popAfterDone bool,
) bool {
	if wb.writeBufferFull() {
		return false
	}

	next := &wb.cache.comp.State
	next.PendingEvictionIndices = append(next.PendingEvictionIndices, transIdx)

	if popAfterDone {
		next.WriteBufferBuf.Pop()
	}

	return true
}

func (wb *writeBufferStage) write() bool {
	next := &wb.cache.comp.State

	if len(next.PendingEvictionIndices) == 0 {
		return false
	}

	transIdx := next.PendingEvictionIndices[0]
	trans := &next.Transactions[transIdx]

	if wb.tooManyInflightEvictions() {
		return false
	}

	if !wb.cache.bottomPort().CanSend() {
		return false
	}

	lowModulePort := wb.cache.findPort(trans.EvictingAddr)
	write := messaging.Msg{Payload: memprotocol.WriteReq{
		PID:       trans.EvictingPID,
		Address:   trans.EvictingAddr,
		Data:      trans.EvictingData,
		DirtyMask: trans.EvictingDirtyMask},
		ID:  wb.cache.comp.NewID(),
		Src: wb.cache.bottomPort().AsRemote(),
		Dst: lowModulePort,

		TrafficBytes: len(trans.EvictingData) + 12,
	}

	trans.EvictionTaskID = wb.cache.comp.TaskTracker().StartReqOut(wb.cache.comp, write, trans.RecvTaskID)
	wb.cache.bottomPort().Send(write)

	trans.HasEvictionWriteReq = true
	trans.EvictionWriteReqMeta = write
	next.PendingEvictionIndices = next.PendingEvictionIndices[1:]
	next.InflightEvictionIndices = append(next.InflightEvictionIndices, transIdx)

	return true
}

func (wb *writeBufferStage) processReturnRsp() bool {
	msg, ok := wb.cache.bottomPort().PeekIncoming()
	if !ok {
		return false
	}

	switch msg.Payload.(type) {
	case memprotocol.DataReadyRsp:

		return wb.processDataReadyRsp(msg)
	case memprotocol.WriteDoneRsp:

		return wb.processWriteDoneRsp(msg)
	default:
		panic("unknown msg type")
	}
}

func (wb *writeBufferStage) processDataReadyRsp(
	msg messaging.Msg,
) bool {
	spec := wb.cache.comp.Spec
	next := &wb.cache.comp.State

	transIdx, found := wb.findInflightFetchIdxByFetchReadReqID(msg.RspTo)
	if !found {
		// Orphaned response: the fetch it answers was discarded by a Reset
		// issued while it was still in flight. Drop it rather than crash.
		wb.cache.bottomPort().RetrieveIncoming()
		return true
	}
	trans := &next.Transactions[transIdx]
	bankIndex := bankID(
		trans.BlockSetID, trans.BlockWayID,
		spec.NumWays,
		len(next.WriteBufferToBankBufs),
	)
	bankBuf := &next.WriteBufferToBankBufs[bankIndex]

	if !bankBuf.CanPush() {
		return false
	}

	if !trans.HasMSHREntry {
		panic("processDataReadyRsp without MSHR entry")
	}

	mshrIdx := wb.lookupMSHRIndex(trans)
	trans.FetchedData = msg.Payload.(memprotocol.DataReadyRsp).Data
	trans.Action = bankWriteFetched
	mshrEntry := &next.MSHRState.Entries[mshrIdx]
	mshrEntry.Data = msg.Payload.(memprotocol.DataReadyRsp).Data
	wb.combineData(mshrIdx)

	// Resolve MSHR transaction pointers before removal
	trans.MSHRData = make([]byte, len(mshrEntry.Data))
	copy(trans.MSHRData, mshrEntry.Data)
	trans.MSHRTransactionIndices = wb.resolveEntryTransactionIndices(mshrEntry)

	// The downstream fetch landed: the data wait is over for every request
	// coalesced on this MSHR entry. Charge a data milestone on each coalesced
	// transaction's req_in at response arrival (keyed to the original request,
	// not the DataReadyRsp), so a waiter that fetched and a waiter that merely
	// coalesced both get their data-arrival point marked.
	for _, coalescedIdx := range trans.MSHRTransactionIndices {
		coalesced := &next.Transactions[coalescedIdx]
		wb.cache.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: coalesced.RecvTaskID,
			Kind:   tasks.MilestoneKindData,
			What:   wb.cache.comp.Name() + ".Bottom",
		})
	}

	cache.MSHRRemove(&next.MSHRState,
		vm.PID(mshrEntry.PID), mshrEntry.Address)

	bankBuf.Push(transIdx)

	wb.removeInflightFetch(transIdx)
	wb.cache.bottomPort().RetrieveIncoming()

	wb.cache.comp.TaskTracker().EndReqOut(trans.FetchTaskID)
	trans.FetchTaskID = 0

	return true
}

func (wb *writeBufferStage) combineData(mshrIdx int) {
	spec := wb.cache.comp.Spec
	next := &wb.cache.comp.State
	mshrEntry := &next.MSHRState.Entries[mshrIdx]
	block := &next.DirectoryState.Sets[mshrEntry.BlockSetID].Blocks[mshrEntry.BlockWayID]

	block.DirtyMask = make([]bool, 1<<spec.Log2BlockSize)

	for _, transIdx := range mshrEntry.TransactionIndices {
		if transIdx < 0 || transIdx >= len(next.Transactions) {
			continue
		}

		trans := &next.Transactions[transIdx]
		if trans.HasRead {
			continue
		}

		block.IsDirty = true
		_, offset := getCacheLineID(trans.WriteAddress, spec.Log2BlockSize)

		for i := 0; i < len(trans.WriteData); i++ {
			if trans.WriteDirtyMask == nil || trans.WriteDirtyMask[i] {
				index := offset + uint64(i)
				mshrEntry.Data[index] = trans.WriteData[i]
				block.DirtyMask[index] = true
			}
		}
	}
}

func (wb *writeBufferStage) findInflightFetchIdxByFetchReadReqID(
	id uint64,
) (int, bool) {
	next := &wb.cache.comp.State

	for _, tIdx := range next.InflightFetchIndices {
		t := &next.Transactions[tIdx]
		if t.FetchReadReqMeta.ID == id {
			return tIdx, true
		}
	}

	return 0, false
}

func (wb *writeBufferStage) removeInflightFetch(transIdx int) {
	next := &wb.cache.comp.State

	for i, idx := range next.InflightFetchIndices {
		if idx == transIdx {
			next.InflightFetchIndices = append(
				next.InflightFetchIndices[:i],
				next.InflightFetchIndices[i+1:]...,
			)

			return
		}
	}

	panic("not found")
}

func (wb *writeBufferStage) processWriteDoneRsp(
	msg messaging.Msg,
) bool {
	next := &wb.cache.comp.State

	for i := len(next.InflightEvictionIndices) - 1; i >= 0; i-- {
		eIdx := next.InflightEvictionIndices[i]
		e := &next.Transactions[eIdx]
		if e.EvictionWriteReqMeta.ID == msg.RspTo {
			next.InflightEvictionIndices = append(
				next.InflightEvictionIndices[:i],
				next.InflightEvictionIndices[i+1:]...,
			)
			if !e.HasFlush {
				delete(next.EvictingList, e.EvictingAddr)
			}
			if e.OwnsFlushLock {
				block := &next.DirectoryState.Sets[e.BlockSetID].Blocks[e.BlockWayID]
				block.IsDirty = false
				block.DirtyMask = nil
				block.IsLocked = false
			}

			// A pure flush eviction (writeBufferFlush) terminates here: its
			// write-back has landed and it has no fetch/write follow-up
			// (unlike evict-and-fetch/evict-and-write, which carry on and are
			// retired downstream). Mark it Removed now; otherwise it lingers
			// in the transaction table and stalls any later Drain, whose
			// quiescence check never clears.
			if e.Action == writeBufferFlush {
				e.Removed = true
			}

			// The downstream write-back ack arrived: the eviction the original
			// request was blocked behind is done. Charge a dependency-class
			// milestone on the request's req_in (keyed to the original request,
			// not the WriteDoneRsp) so the eviction wait is marked resolved.
			wb.cache.comp.TaskTracker().AddMilestone(tasks.Milestone{
				TaskID: e.RecvTaskID,
				Kind:   tasks.MilestoneKindData,
				What:   wb.cache.comp.Name() + ".evict",
			})

			wb.cache.bottomPort().RetrieveIncoming()
			wb.cache.comp.TaskTracker().EndReqOut(e.EvictionTaskID)
			e.EvictionTaskID = 0

			return true
		}
	}

	// Orphaned eviction ack: the eviction it answers was discarded by a Reset
	// issued while the write-back was still in flight. Drop it rather than
	// crash.
	wb.cache.bottomPort().RetrieveIncoming()
	return true
}

func (wb *writeBufferStage) writeBufferFull() bool {
	next := &wb.cache.comp.State
	spec := wb.cache.comp.Spec
	numEntry := len(next.PendingEvictionIndices) + len(next.InflightEvictionIndices)
	return numEntry >= spec.WriteBufferCapacity
}

func (wb *writeBufferStage) tooManyInflightFetches() bool {
	next := &wb.cache.comp.State
	spec := wb.cache.comp.Spec
	return len(next.InflightFetchIndices) >= spec.MaxInFlightFetches
}

func (wb *writeBufferStage) tooManyInflightEvictions() bool {
	next := &wb.cache.comp.State
	spec := wb.cache.comp.Spec
	return len(next.InflightEvictionIndices) >= spec.MaxInFlightEvictions
}

func (wb *writeBufferStage) Reset() {
	next := &wb.cache.comp.State
	next.WriteBufferBuf.Clear()
}

// lookupMSHRIndex finds the current index of the MSHR entry for this
// transaction.  The stored MSHREntryIndex may be stale because MSHRRemove
// shifts entries, so we re-query by PID+Address.
func (wb *writeBufferStage) lookupMSHRIndex(trans *transactionState) int {
	next := &wb.cache.comp.State
	idx, found := cache.MSHRQuery(&next.MSHRState, trans.FetchPID, trans.FetchAddress)
	if !found {
		panic("lookupMSHRIndex: MSHR entry not found")
	}
	return idx
}

// resolveEntryTransactionIndices collects the transaction indices from
// the MSHR entry's TransactionIndices.
func (wb *writeBufferStage) resolveEntryTransactionIndices(
	entry *cache.MSHREntryState,
) []int {
	next := &wb.cache.comp.State
	result := make([]int, 0, len(entry.TransactionIndices))
	for _, transIdx := range entry.TransactionIndices {
		if transIdx >= 0 && transIdx < len(next.Transactions) {
			result = append(result, transIdx)
		}
	}
	return result
}

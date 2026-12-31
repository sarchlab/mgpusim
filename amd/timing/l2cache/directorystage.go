package l2cache

import (
	"fmt"

	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/vm"

	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
)

type directoryStage struct {
	cache *pipelineMW
}

// Tick runs NumReqPerCycle times per cycle, and each run moves the directory
// clock one step. A transaction is admitted before the step of the same run.
func (ds *directoryStage) Tick() (madeProgress bool) {
	next := &ds.cache.comp.State
	step := ds.cache.dirAdmissionStep(ds.cache.currentCycle())

	next.DirStep = step
	if next.DirStageBuf.Size() > 0 {
		madeProgress = ds.acceptNewTransaction() || madeProgress
	}

	next.DirStep = step + 1
	if ds.cache.comp.Spec.SameLineWriteHitInterval > 0 {
		madeProgress = next.DirPipeline.DrainReadyOrdered(&next.DirPostPipelineBuf, ds.mustKeepOrder) || madeProgress
	} else {
		madeProgress = next.DirPipeline.DrainReady(&next.DirPostPipelineBuf) || madeProgress
	}

	if next.DirPostPipelineBuf.Size() > 0 {
		madeProgress = ds.processTransaction() || madeProgress
	}

	return madeProgress
}

// Keep writes ordered with reads and writes to the same line.
func (ds *directoryStage) mustKeepOrder(i, j int) bool {
	c := ds.cache.comp
	a, b := &c.State.Transactions[i], &c.State.Transactions[j]
	if a.MaintenanceLookup || b.MaintenanceLookup {
		return true
	}
	if !a.HasWrite && !b.HasWrite {
		return false
	}
	x, xp := ds.transAddrPID(a)
	y, yp := ds.transAddrPID(b)
	return xp == yp && x>>c.Spec.Log2BlockSize == y>>c.Spec.Log2BlockSize
}

// processTransaction issues transactions that have left the directory
// pipeline, up to NumReqPerCycle per step. A transaction that waits for an
// earlier access to its own cache line keeps its place; the transactions behind
// it within DirIssueWindow may pass it, except those for the same line. Any
// other reason to wait stalls the queue. This keeps same-line order among the
// entries of the post-pipeline buffer only: with independent lanes, the
// pipeline in front of it may already have reordered independent accesses.
// Pipelined write hits preserve same-line dependencies during that traversal.
func (ds *directoryStage) processTransaction() bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	issued := 0

	var blocked cache.BlockedLines

	cache.ScanWindow(&next.DirPostPipelineBuf, spec.DirIssueWindow, func(pos, idx int) cache.ScanVerdict {
		if issued >= spec.NumReqPerCycle {
			return cache.ScanStop
		}

		trans := &next.Transactions[idx]
		if trans.MaintenanceLookup && pos != 0 {
			return cache.ScanStop
		}

		// The directory pipeline traversal is done; the transaction is now being
		// processed. Mark that interval as work (not a blocking reason) before the
		// EvictingList gate and before doRead/doWrite, so it is not absorbed by a
		// same-tick MSHR/hit/bank milestone. Emitted even on the evicting
		// early-stop path so a transaction parked behind an in-flight eviction
		// still gets its pipeline interval marked work. Re-emitted on retries; the
		// (Kind, What) dedup keeps the first.
		ds.cache.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: trans.RecvTaskID,
			Kind:   tasks.MilestoneKindWork,
			What:   ds.cache.comp.Name() + ".dir_pipeline",
		})

		if !trans.MaintenanceLookup {
			// An in-flight eviction of the line stalls the queue before any
			// bypass is considered. EvictingList is keyed by address alone,
			// so it also covers a line that another address space holds.
			if ds.evicting(trans) {
				return cache.ScanStop
			}

			if ds.waitsForLine(trans, &blocked) {
				return cache.ScanSkip
			}
		}

		// A transaction that cannot proceed keeps its place with its gates
		// unchanged, so repeating it within this step cannot succeed.
		if !ds.issue(idx, trans) {
			return cache.ScanStop
		}

		issued++

		return cache.ScanTake
	})

	return issued > 0
}

// waitsForLine reports whether a transaction must stay behind an earlier
// access to its cache line: one that this scan has passed over, or one that
// holds the line's block. It lists the line of a transaction that waits. With
// a FIFO window the handlers find the same hazard and stall the queue, so the
// check is skipped.
func (ds *directoryStage) waitsForLine(trans *transactionState, blocked *cache.BlockedLines) bool {
	spec := ds.cache.comp.Spec
	if spec.DirIssueWindow <= 1 {
		return false
	}

	addr, pid := ds.transAddrPID(trans)
	line, _ := getCacheLineID(addr, spec.Log2BlockSize)

	if blocked.Has(pid, line) {
		return true
	}

	if !ds.lineHazard(pid, line, trans.HasWrite) {
		return false
	}

	blocked.Add(pid, line)

	return true
}

func (ds *directoryStage) lineHazard(pid vm.PID, line uint64, write bool) bool {
	c := ds.cache.comp
	s, spec := &c.State, c.Spec
	if !write || spec.SameLineWriteHitInterval == 0 {
		return spec.SetSelector().LineHazard(&s.DirectoryState, &s.MSHRState,
			spec.NumSets, 1<<spec.Log2BlockSize, pid, line, write)
	}
	if _, ok := cache.MSHRQuery(&s.MSHRState, pid, line); ok {
		return false
	}
	set, way, found := spec.SetSelector().Lookup(&s.DirectoryState, spec.NumSets, 1<<spec.Log2BlockSize, pid, line)
	return found && !ds.canWriteHit(set, way)
}

// evicting reports whether the line that an access targets is still being
// evicted to lower memory.
func (ds *directoryStage) evicting(trans *transactionState) bool {
	next := &ds.cache.comp.State
	cacheLineID, _ := getCacheLineID(trans.accessReqAddress(), ds.cache.comp.Spec.Log2BlockSize)
	_, evicting := next.EvictingList[cacheLineID]

	return evicting
}

// issue performs the directory lookup of a transaction and sends it on. It
// reports whether the transaction left the directory stage.
func (ds *directoryStage) issue(idx int, trans *transactionState) bool {
	if trans.MaintenanceLookup {
		ds.processMaintenanceLookup(trans)

		return true
	}

	if trans.HasRead {
		return ds.doRead(idx, trans)
	}

	return ds.doWrite(idx, trans)
}

// acceptNewTransaction moves transactions from the directory stage buffer into
// the directory pipeline, up to NumReqPerCycle per step and while the pipeline
// has room. A transaction whose tag bank has no lookup port left this cycle
// waits in the buffer; the transactions behind it within DirAdmitWindow may
// pass it. Transactions of one bank leave the buffer in the order they entered
// it, because a bank that turns one away has no port for a younger one either.
func (ds *directoryStage) acceptNewTransaction() bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	cycle := ds.cache.currentCycle()
	budget := ds.admitBudget()
	admitted := 0

	cache.ScanWindow(&next.DirStageBuf, spec.DirAdmitWindow, func(pos, transIdx int) cache.ScanVerdict {
		if admitted >= budget || !ds.pipelineHasRoom() {
			return cache.ScanStop
		}

		trans := &next.Transactions[transIdx]
		if trans.MaintenanceLookup {
			// A maintenance lookup takes no tag port and keeps its place in
			// the queue: it neither passes nor is passed.
			if pos != 0 {
				return cache.ScanStop
			}
		} else if !next.TagPorts.Acquire(spec.TagBanks, cycle, trans.accessReqAddress()>>spec.Log2BlockSize) {
			trans.TagPortWaited = true

			return cache.ScanSkip
		}

		ds.admit(transIdx)
		admitted++

		return cache.ScanTake
	})

	return admitted > 0
}

// admitBudget returns how many transactions may start their lookup in a
// step. The directory pipeline takes DirectoryWidth transactions per step. A
// zero-latency directory has no pipeline to enforce that, so the width bounds
// its admission here, whatever the capacity of the post-pipeline buffer.
func (ds *directoryStage) admitBudget() int {
	spec := ds.cache.comp.Spec
	if spec.DirLatency == 0 {
		return min(spec.NumReqPerCycle, spec.DirectoryWidth)
	}

	return spec.NumReqPerCycle
}

// pipelineHasRoom reports whether the directory pipeline, or the post-pipeline
// buffer that a zero-latency directory enters directly, can take a transaction.
func (ds *directoryStage) pipelineHasRoom() bool {
	next := &ds.cache.comp.State
	if ds.cache.comp.Spec.DirLatency == 0 {
		return next.DirPostPipelineBuf.CanPush()
	}

	return next.DirPipeline.CanPush()
}

// admit starts the directory lookup of a transaction.
func (ds *directoryStage) admit(transIdx int) {
	next := &ds.cache.comp.State

	ds.startDirPipeline(transIdx)

	if ds.cache.comp.Spec.DirLatency == 0 {
		next.DirPostPipelineBuf.Push(transIdx)
	} else {
		next.DirPipeline.Push(transIdx)
	}
}

func (ds *directoryStage) Reset() {
	next := &ds.cache.comp.State
	next.DirPipeline.Clear()
	next.DirPostPipelineBuf.Clear()
	next.DirStageBuf.Clear()
}

func (ds *directoryStage) doRead(transIdx int, trans *transactionState) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	cachelineID, _ := getCacheLineID(trans.ReadAddress, spec.Log2BlockSize)

	mshrIdx, found := cache.MSHRQuery(
		&next.MSHRState, trans.ReadPID, cachelineID)
	if found {
		return ds.handleReadMSHRHit(transIdx, trans, mshrIdx)
	}

	setID, wayID, blockFound := spec.SetSelector().Lookup(
		&next.DirectoryState,
		spec.NumSets, 1<<spec.Log2BlockSize,
		trans.ReadPID, cachelineID)
	if blockFound {
		return ds.handleReadHit(transIdx, trans, setID, wayID)
	}

	return ds.handleReadMiss(transIdx, trans)
}

func (ds *directoryStage) handleReadMSHRHit(
	transIdx int,
	trans *transactionState,
	mshrIdx int,
) bool {
	next := &ds.cache.comp.State

	trans.MSHREntryIndex = mshrIdx
	trans.HasMSHREntry = true
	next.MSHRState.Entries[mshrIdx].TransactionIndices = append(
		next.MSHRState.Entries[mshrIdx].TransactionIndices,
		transIdx)

	ds.endDirPipeline(trans)

	ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
		TaskID: trans.RecvTaskID,
		What:   "read-mshr-hit",
	})

	return true
}

func (ds *directoryStage) handleReadHit(
	transIdx int,
	trans *transactionState,
	setID, wayID int,
) bool {
	next := &ds.cache.comp.State
	block := &next.DirectoryState.Sets[setID].Blocks[wayID]
	if block.IsLocked {
		return false
	}

	ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
		TaskID: trans.RecvTaskID,
		What:   "read-hit",
	})

	return ds.readFromBank(transIdx, trans, setID, wayID)
}

func (ds *directoryStage) handleReadMiss(transIdx int, trans *transactionState) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	cacheLineID, _ := getCacheLineID(trans.ReadAddress, spec.Log2BlockSize)

	if cache.MSHRIsFull(&next.MSHRState, spec.NumMSHREntries) {
		return false
	}

	blockSize := 1 << spec.Log2BlockSize
	victimSetID, victimWayID := spec.SetSelector().FindVictim(
		&next.DirectoryState,
		spec.NumSets, blockSize,
		cacheLineID)
	if spec.InsertNonTemporalAtLRU && trans.ReadNonTemporal {
		victimWayID = preferEmptyWay(&next.DirectoryState.Sets[victimSetID], victimWayID)
	}
	victim := &next.DirectoryState.Sets[victimSetID].Blocks[victimWayID]

	if victim.IsLocked || victim.ReadCount > 0 {
		return false
	}

	if ds.needEviction(victim) {
		ok := ds.evict(transIdx, trans, victimSetID, victimWayID)
		if ok {
			ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
				TaskID: trans.RecvTaskID,
				What:   "read-miss",
			})
		}

		return ok
	}

	ok := ds.fetch(transIdx, trans, victimSetID, victimWayID)
	if ok {
		ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
			TaskID: trans.RecvTaskID,
			What:   "read-miss",
		})
	}

	return ok
}

func (ds *directoryStage) doWrite(transIdx int, trans *transactionState) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	cachelineID, _ := getCacheLineID(trans.WriteAddress, spec.Log2BlockSize)

	mshrIdx, found := cache.MSHRQuery(
		&next.MSHRState, trans.WritePID, cachelineID)
	if found {
		ok := ds.doWriteMSHRHit(transIdx, trans, mshrIdx)
		if ok {
			ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
				TaskID: trans.RecvTaskID,
				What:   "write-mshr-hit",
			})
		}

		return ok
	}

	setID, wayID, blockFound := spec.SetSelector().Lookup(
		&next.DirectoryState,
		spec.NumSets, 1<<spec.Log2BlockSize,
		trans.WritePID, cachelineID)
	if blockFound {
		ok := ds.doWriteHit(transIdx, trans, setID, wayID)
		if ok {
			ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
				TaskID: trans.RecvTaskID,
				What:   "write-hit",
			})
		}

		return ok
	}

	ok := ds.doWriteMiss(transIdx, trans)
	if ok {
		ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
			TaskID: trans.RecvTaskID,
			What:   "write-miss",
		})
	}

	return ok
}

func (ds *directoryStage) doWriteMSHRHit(
	transIdx int,
	trans *transactionState,
	mshrIdx int,
) bool {
	next := &ds.cache.comp.State
	trans.MSHREntryIndex = mshrIdx
	trans.HasMSHREntry = true
	next.MSHRState.Entries[mshrIdx].TransactionIndices = append(
		next.MSHRState.Entries[mshrIdx].TransactionIndices,
		transIdx)

	ds.endDirPipeline(trans)

	return true
}

func (ds *directoryStage) doWriteHit(
	transIdx int,
	trans *transactionState,
	setID, wayID int,
) bool {
	if !ds.canWriteHit(setID, wayID) || !ds.writeToBank(transIdx, trans, setID, wayID) {
		return false
	}
	c := ds.cache.comp
	if interval := c.Spec.SameLineWriteHitInterval; interval > 0 {
		slot := &c.State.WriteHits[setID*c.Spec.NumWays+wayID]
		slot.Pending++
		slot.NextCycle = ds.cache.currentCycle() + uint64(interval)
	}
	return true
}

// A write can share a lock held by other resident write hits. A fill,
// replacement, maintenance operation, or live reader retains exclusivity.
// When issue spacing is the remaining gate, wake the cache on the eligible cycle.
func (ds *directoryStage) canWriteHit(set, way int) bool {
	c := ds.cache.comp
	block := &c.State.DirectoryState.Sets[set].Blocks[way]
	if c.Spec.SameLineWriteHitInterval == 0 {
		return !block.IsLocked && block.ReadCount == 0
	}
	slot := &c.State.WriteHits[set*c.Spec.NumWays+way]
	if block.ReadCount > 0 || (block.IsLocked && slot.Pending == 0) {
		return false
	}
	if slot.NextCycle > ds.cache.currentCycle() {
		c.TickAt(timing.VTimeInPicoSec(slot.NextCycle) * c.Spec.Freq.Period())
		return false
	}
	return true
}

// A new occupant of this way never inherits the replaced line's issue delay.
func (ds *directoryStage) resetWriteHit(set, way int) {
	c := ds.cache.comp
	if c.Spec.SameLineWriteHitInterval > 0 {
		c.State.WriteHits[set*c.Spec.NumWays+way] = writeHitState{}
	}
}

func (ds *directoryStage) doWriteMiss(transIdx int, trans *transactionState) bool {
	spec := ds.cache.comp.Spec
	if ds.isWritingFullLine(trans, spec.Log2BlockSize) {
		return ds.writeFullLineMiss(transIdx, trans)
	}

	return ds.writePartialLineMiss(transIdx, trans)
}

func (ds *directoryStage) writeFullLineMiss(transIdx int, trans *transactionState) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	cachelineID, _ := getCacheLineID(trans.WriteAddress, spec.Log2BlockSize)

	blockSize := 1 << spec.Log2BlockSize
	victimSetID, victimWayID := spec.SetSelector().FindVictim(
		&next.DirectoryState,
		spec.NumSets, blockSize,
		cachelineID)
	victim := &next.DirectoryState.Sets[victimSetID].Blocks[victimWayID]

	if victim.IsLocked || victim.ReadCount > 0 {
		return false
	}

	if ds.needEviction(victim) {
		return ds.evict(transIdx, trans, victimSetID, victimWayID)
	}

	if !ds.writeToBank(transIdx, trans, victimSetID, victimWayID) {
		return false
	}
	ds.resetWriteHit(victimSetID, victimWayID)
	return true
}

func (ds *directoryStage) writePartialLineMiss(transIdx int, trans *transactionState) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	cachelineID, _ := getCacheLineID(trans.WriteAddress, spec.Log2BlockSize)

	if cache.MSHRIsFull(&next.MSHRState, spec.NumMSHREntries) {
		return false
	}

	blockSize := 1 << spec.Log2BlockSize
	victimSetID, victimWayID := spec.SetSelector().FindVictim(
		&next.DirectoryState,
		spec.NumSets, blockSize,
		cachelineID)
	victim := &next.DirectoryState.Sets[victimSetID].Blocks[victimWayID]

	if victim.IsLocked || victim.ReadCount > 0 {
		return false
	}

	if ds.needEviction(victim) {
		return ds.evict(transIdx, trans, victimSetID, victimWayID)
	}

	return ds.fetch(transIdx, trans, victimSetID, victimWayID)
}

func (ds *directoryStage) readFromBank(
	transIdx int,
	trans *transactionState,
	setID, wayID int,
) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	numBanks := len(next.DirToBankBufs)
	bank := bankID(setID, wayID, spec.NumWays, numBanks)
	bankBuf := &next.DirToBankBufs[bank]

	if !bankBuf.CanPush() {
		return false
	}

	cache.DirectoryVisit(&next.DirectoryState, setID, wayID)

	block := &next.DirectoryState.Sets[setID].Blocks[wayID]
	block.ReadCount++
	trans.BlockSetID = setID
	trans.BlockWayID = wayID
	trans.HasBlock = true
	trans.Action = bankReadHit

	ds.endDirPipeline(trans)
	bankBuf.Push(transIdx)

	return true
}

func (ds *directoryStage) writeToBank(
	transIdx int,
	trans *transactionState,
	setID, wayID int,
) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	numBanks := len(next.DirToBankBufs)
	bank := bankID(setID, wayID, spec.NumWays, numBanks)
	bankBuf := &next.DirToBankBufs[bank]

	if !bankBuf.CanPush() {
		return false
	}

	addr := trans.WriteAddress
	cachelineID, _ := getCacheLineID(addr, spec.Log2BlockSize)

	cache.DirectoryVisit(&next.DirectoryState, setID, wayID)
	block := &next.DirectoryState.Sets[setID].Blocks[wayID]
	block.IsLocked = true
	block.Tag = cachelineID
	block.IsValid = true
	block.PID = uint32(trans.WritePID)
	trans.BlockSetID = setID
	trans.BlockWayID = wayID
	trans.HasBlock = true
	trans.Action = bankWriteHit

	ds.endDirPipeline(trans)
	bankBuf.Push(transIdx)

	return true
}

func (ds *directoryStage) evict(
	transIdx int,
	trans *transactionState,
	victimSetID, victimWayID int,
) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	bankNum := bankID(victimSetID, victimWayID,
		spec.NumWays, len(next.DirToBankBufs))
	bankBuf := &next.DirToBankBufs[bankNum]

	if !bankBuf.CanPush() {
		return false
	}

	var (
		addr uint64
		pid  vm.PID
	)

	if trans.HasRead {
		addr = trans.ReadAddress
		pid = trans.ReadPID
	} else {
		addr = trans.WriteAddress
		pid = trans.WritePID
	}

	cacheLineID, _ := getCacheLineID(addr, spec.Log2BlockSize)

	ds.resetWriteHit(victimSetID, victimWayID)
	ds.updateTransForEviction(transIdx, trans, victimSetID, victimWayID, pid, cacheLineID)
	ds.updateVictimBlockMetaData(victimSetID, victimWayID, cacheLineID, pid, trans.ReadNonTemporal)

	ds.endDirPipeline(trans)
	bankBuf.Push(transIdx)

	if next.EvictingList == nil {
		next.EvictingList = make(map[uint64]bool)
	}
	next.EvictingList[trans.VictimTag] = true

	return true
}

func (ds *directoryStage) updateVictimBlockMetaData(
	setID, wayID int,
	cacheLineID uint64,
	pid vm.PID, nt bool,
) {
	next := &ds.cache.comp.State
	block := &next.DirectoryState.Sets[setID].Blocks[wayID]
	block.Tag = cacheLineID
	block.PID = uint32(pid)
	block.IsLocked = true
	block.IsDirty = false
	ds.insertLine(setID, wayID, nt)
}

func (ds *directoryStage) updateTransForEviction(
	transIdx int,
	trans *transactionState,
	victimSetID, victimWayID int,
	pid vm.PID,
	cacheLineID uint64,
) {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State
	victim := &next.DirectoryState.Sets[victimSetID].Blocks[victimWayID]

	trans.Action = bankEvictAndFetch
	trans.HasVictim = true
	trans.VictimPID = vm.PID(victim.PID)
	trans.VictimTag = victim.Tag
	trans.VictimCacheAddress = victim.CacheAddress
	if victim.DirtyMask != nil {
		trans.VictimDirtyMask = make([]bool, len(victim.DirtyMask))
		copy(trans.VictimDirtyMask, victim.DirtyMask)
	}

	trans.BlockSetID = victimSetID
	trans.BlockWayID = victimWayID
	trans.HasBlock = true
	trans.EvictingPID = trans.VictimPID
	trans.EvictingAddr = trans.VictimTag
	trans.EvictingDirtyMask = trans.VictimDirtyMask

	if ds.evictionNeedFetch(trans, spec.Log2BlockSize) {
		mshrIdx := cache.MSHRAdd(
			&next.MSHRState, spec.NumMSHREntries,
			pid, cacheLineID)
		entry := &next.MSHRState.Entries[mshrIdx]
		entry.BlockSetID = victimSetID
		entry.BlockWayID = victimWayID
		entry.HasBlock = true
		entry.TransactionIndices = append(
			entry.TransactionIndices, transIdx)
		trans.MSHREntryIndex = mshrIdx
		trans.HasMSHREntry = true
		trans.FetchPID = pid
		trans.FetchAddress = cacheLineID
		trans.Action = bankEvictAndFetch
	} else {
		trans.Action = bankEvictAndWrite
	}
}

func (ds *directoryStage) evictionNeedFetch(t *transactionState, log2BlockSize uint64) bool {
	if !t.HasWrite {
		return true
	}

	if ds.isWritingFullLine(t, log2BlockSize) {
		return false
	}

	return true
}

func (ds *directoryStage) fetch(
	transIdx int,
	trans *transactionState,
	setID, wayID int,
) bool {
	spec := ds.cache.comp.Spec
	next := &ds.cache.comp.State

	addr, pid := ds.transAddrPID(trans)
	cacheLineID, _ := getCacheLineID(addr, spec.Log2BlockSize)

	bankNum := bankID(setID, wayID,
		spec.NumWays, len(next.DirToBankBufs))
	bankBuf := &next.DirToBankBufs[bankNum]

	if !bankBuf.CanPush() {
		return false
	}

	mshrIdx := cache.MSHRAdd(
		&next.MSHRState, spec.NumMSHREntries,
		pid, cacheLineID)
	trans.MSHREntryIndex = mshrIdx
	trans.HasMSHREntry = true
	trans.BlockSetID = setID
	trans.BlockWayID = wayID
	trans.HasBlock = true

	ds.resetWriteHit(setID, wayID)
	ds.updateBlockForFetch(next, setID, wayID, cacheLineID, pid, trans.ReadNonTemporal)

	ds.cache.comp.TaskTracker().AddTag(tasks.Tag{
		TaskID: trans.RecvTaskID,
		What: fmt.Sprintf("add-mshr-entry-0x%x-0x%x",
			next.MSHRState.Entries[mshrIdx].Address,
			next.DirectoryState.Sets[setID].Blocks[wayID].Tag),
	})

	ds.endDirPipeline(trans)

	trans.Action = writeBufferFetch
	trans.FetchPID = pid
	trans.FetchAddress = cacheLineID
	bankBuf.Push(transIdx)

	ds.addMSHREntryBlock(next, mshrIdx, setID, wayID, transIdx)

	return true
}

func (ds *directoryStage) transAddrPID(
	trans *transactionState,
) (uint64, vm.PID) {
	if trans.HasRead {
		return trans.ReadAddress, trans.ReadPID
	}

	return trans.WriteAddress, trans.WritePID
}

func (ds *directoryStage) updateBlockForFetch(
	next *state, setID, wayID int,
	cacheLineID uint64, pid vm.PID, nt bool,
) {
	block := &next.DirectoryState.Sets[setID].Blocks[wayID]
	block.IsLocked = true
	block.Tag = cacheLineID
	block.PID = uint32(pid)
	block.IsValid = true
	ds.insertLine(setID, wayID, nt)
}

func (ds *directoryStage) addMSHREntryBlock(
	next *state, mshrIdx, setID, wayID int,
	transIdx int,
) {
	entry := &next.MSHRState.Entries[mshrIdx]
	entry.BlockSetID = setID
	entry.BlockWayID = wayID
	entry.HasBlock = true
	entry.TransactionIndices = append(
		entry.TransactionIndices, transIdx)
}

func (ds *directoryStage) isWritingFullLine(trans *transactionState, log2BlockSize uint64) bool {
	if len(trans.WriteData) != (1 << log2BlockSize) {
		return false
	}

	if trans.WriteDirtyMask != nil {
		for _, dirty := range trans.WriteDirtyMask {
			if !dirty {
				return false
			}
		}
	}

	return true
}

func (ds *directoryStage) needEviction(victim *cache.BlockState) bool {
	return victim.IsValid && victim.IsDirty
}

// startDirPipeline opens a pipeline subtask, parented to the request's req_in
// task, that covers the transaction's traversal of the directory stage (the
// directory pipeline latency plus the wait in the post-pipeline buffer). The
// subtask id is stored on the transaction and the task is ended in
// endDirPipeline when the transaction leaves the directory stage.
func (ds *directoryStage) startDirPipeline(transIdx int) {
	trans := &ds.cache.comp.State.Transactions[transIdx]

	if trans.TagPortWaited {
		ds.cache.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: trans.RecvTaskID,
			Kind:   tasks.MilestoneKindHardwareResource,
			What:   ds.cache.comp.Name() + ".tag_port",
		})
	}

	trans.DirPipelinePID = ds.cache.comp.TaskTracker().StartTask(ds.cache.comp, tasks.StartInfo{
		ParentID: trans.RecvTaskID,
		Kind:     tasks.KindPipeline,
		What:     ds.cache.comp.Name() + ".dir_pipeline",
	})
}

// endDirPipeline closes the directory-pipeline subtask opened in
// startDirPipeline. A handler calls it once it has decided to send the
// transaction on; the transaction then leaves the post-pipeline buffer.
func (ds *directoryStage) endDirPipeline(trans *transactionState) {
	if trans.DirPipelinePID != 0 {
		ds.cache.comp.TaskTracker().EndTask(trans.DirPipelinePID)
		trans.DirPipelinePID = 0
	}
}

// A low-priority fill must not keep reusing one way while the set has space.
func preferEmptyWay(set *cache.SetState, fallback int) int {
	for _, w := range set.LRUOrder {
		b := &set.Blocks[w]
		if !b.IsValid && !b.IsLocked && b.ReadCount == 0 {
			return w
		}
	}
	return fallback
}

// Use the same insertion rule for clean replacements and dirty evictions.
// Keep unused ways ahead of the incoming line for subsequent ordinary fills.
func (ds *directoryStage) insertLine(setID, wayID int, nonTemporal bool) {
	comp := ds.cache.comp
	directory := &comp.State.DirectoryState
	cache.DirectoryVisit(directory, setID, wayID)
	if !nonTemporal || !comp.Spec.InsertNonTemporalAtLRU {
		return
	}
	set := &directory.Sets[setID]
	order := set.LRUOrder
	for i, w := range order {
		if set.Blocks[w].IsValid {
			copy(order[i+1:], order[i:])
			order[i] = wayID
			return
		}
	}
}

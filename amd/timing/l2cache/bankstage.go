package l2cache

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
)

type bankStage struct {
	cache  *pipelineMW
	bankID int

	pipelineWidth int
}

func (s *bankStage) Tick() (madeProgress bool) {
	spec := s.cache.comp.Spec

	// A failed finalizeTrans has scanned every post-pipeline entry, and neither
	// phase changes its own gates when it fails, so a repeat cannot succeed.
	for i := 0; i < spec.NumReqPerCycle; i++ {
		if !s.finalizeTrans() {
			break
		}
		madeProgress = true
	}

	madeProgress = s.tickPipeline() || madeProgress

	// The bank pipeline takes BankWidth transactions per cycle and then
	// closes the bank to every input. A zero-latency bank has no pipeline to
	// enforce that, so the entries that reach its post-pipeline buffer are
	// counted here, whatever the capacity of that buffer.
	postBuf := &s.cache.comp.State.BankPostPipelineBufs[s.bankID]
	entered := 0

	for i := 0; i < spec.NumReqPerCycle; i++ {
		if spec.BankLatency == 0 && entered >= spec.BankWidth {
			break
		}

		before := postBuf.Size()
		if !s.pullFromBuf() {
			break
		}
		entered += postBuf.Size() - before
		madeProgress = true
	}

	return madeProgress
}

func (s *bankStage) tickPipeline() bool {
	next := &s.cache.comp.State
	bankPipeline := &next.BankPipelines[s.bankID]
	bankPostBuf := &next.BankPostPipelineBufs[s.bankID]
	if s.cache.comp.Spec.SameLineWriteHitInterval > 0 {
		return bankPipeline.DrainReadyOrdered(bankPostBuf, func(i, j int) bool {
			a, b := &next.Transactions[i], &next.Transactions[j]
			return a.Action == bankWriteHit && b.Action == bankWriteHit &&
				a.BlockSetID == b.BlockSetID && a.BlockWayID == b.BlockWayID
		})
	}
	return bankPipeline.DrainReady(bankPostBuf)
}

func (s *bankStage) Reset() {
	next := &s.cache.comp.State
	next.DirToBankBufs[s.bankID].Clear()
	next.BankPipelines[s.bankID].Clear()
	next.BankPostPipelineBufs[s.bankID].Clear()
	next.BankInflightTransCounts[s.bankID] = 0
}

func (s *bankStage) pullFromBuf() bool {
	next := &s.cache.comp.State
	spec := s.cache.comp.Spec

	wbBuf := &next.WriteBufferToBankBufs[s.bankID]
	if wbBuf.Size() == 0 && next.DirToBankBufs[s.bankID].Size() == 0 {
		return false
	}

	if !s.canAcceptIntoPipeline(*next) {
		return false
	}

	// Check write buffer to bank buffer first
	if wbBuf.Size() > 0 {
		transIdx, _ := wbBuf.Pop()
		// Only split after reserving bank capacity. A forwarded line
		// occupies the same lane for the same duration as an ordinary fill.
		if s.canForward(next, &next.Transactions[transIdx]) {
			transIdx = next.forwardFill(transIdx)
		}
		s.acceptIntoPipeline(next, spec, transIdx)
		next.BankInflightTransCounts[s.bankID]++
		return true
	}

	return s.pullFromDirBuffer(next, spec)
}

// All waiters on a merged miss must use the same local instruction port.
// Mixed fills and backpressure follow the ordinary install-then-reply path.
func (s *bankStage) canForward(next *state, t *transactionState) bool {
	c := s.cache.comp
	if t.Action != bankWriteFetched || !t.HasRead || t.HasWrite || c.Spec.BankLatency == 0 ||
		!next.MSHRStageBuf.CanPush() || len(t.MSHRTransactionIndices) == 0 {
		return false
	}
	src := t.ReadMeta.Src
	dir := c.Resources.XCDDirectory
	if dir == nil || !dir.LocalInstructionRead(c.Ports.Bottom.AsRemote(), src) {
		return false
	}
	for _, idx := range t.MSHRTransactionIndices {
		waiter := &next.Transactions[idx]
		if !waiter.HasRead || waiter.HasWrite || waiter.ReadMeta.Src != src {
			return false
		}
	}
	return true
}

// The MSHR owns the response and may recycle the original slot before
// installation completes. Give the locked way its own transaction and a
// private copy of the bytes since a response can leave the component first.
func (s *state) forwardFill(idx int) int {
	t := &s.Transactions[idx]
	s.MSHRStageBuf.Push(idx)
	return s.allocTransaction(transactionState{
		Action: bankInstallForwarded, HasBlock: true,
		BlockSetID: t.BlockSetID, BlockWayID: t.BlockWayID,
		FetchPID: t.FetchPID, FetchAddress: t.FetchAddress,
		MSHRData: slices.Clone(t.MSHRData),
	})
}

func (s *bankStage) canAcceptIntoPipeline(cur state) bool {
	spec := s.cache.comp.Spec

	if spec.BankLatency > 0 {
		return cur.BankPipelines[s.bankID].CanPush()
	}

	// No pipeline - check post-buf capacity
	return cur.BankPostPipelineBufs[s.bankID].CanPush()
}

// pullFromDirBuffer moves one transaction from the directory-to-bank buffer
// into the bank, and reports whether it did.
//
// Two gates protect the way down to the write buffer: a full write buffer
// must not be jammed, and one bank lane stays reserved for up-going
// transactions. In FIFO order they hold back every transaction from the
// directory. With a BankAdmitWindow above one they hold back only evictions
// and fetches, and the read and write hits behind those within the window
// pass them.
func (s *bankStage) pullFromDirBuffer(next *state, spec Spec) bool {
	downwardHeld := !next.WriteBufferBuf.CanPush() ||
		next.BankDownwardInflightTransCounts[s.bankID] >= s.pipelineWidth-1
	fifo := spec.BankAdmitWindow <= 1
	pulled := false

	cache.ScanWindow(&next.DirToBankBufs[s.bankID], spec.BankAdmitWindow, func(_, transIdx int) cache.ScanVerdict {
		if pulled {
			return cache.ScanStop
		}

		if downwardHeld && (fifo || next.Transactions[transIdx].Action.goesDown()) {
			return cache.ScanSkip
		}

		s.enterBank(next, spec, transIdx)
		pulled = true

		return cache.ScanTake
	})

	return pulled
}

// enterBank starts the bank visit of a transaction from the directory. A
// plain fetch has no bank work and goes straight to the write buffer.
func (s *bankStage) enterBank(next *state, spec Spec, transIdx int) {
	t := &next.Transactions[transIdx]

	if t.Action == writeBufferFetch {
		next.WriteBufferBuf.Push(transIdx)
		return
	}

	s.acceptIntoPipeline(next, spec, transIdx)
	next.BankInflightTransCounts[s.bankID]++

	switch t.Action {
	case bankEvict, bankEvictAndFetch, bankEvictAndWrite:
		next.BankDownwardInflightTransCounts[s.bankID]++
	}
}

func (s *bankStage) acceptIntoPipeline(next *state, spec Spec, transIdx int) {
	trans := &next.Transactions[transIdx]

	// Open the bank subtask spanning this data-array pipeline traversal, a child
	// of the req_in, so the ".bank" work milestone has a corresponding child bar
	// and the bank latency is not an unexplained tail before the response. A
	// transaction that visits the bank more than once (e.g. evict then fill)
	// opens one subtask per visit, each closed in finishBank.
	// A forwarded installation has its own pipeline task with no parent.
	if trans.hasReqMeta() || trans.Action == bankInstallForwarded {
		trans.BankPID = s.cache.comp.TaskTracker().StartTask(s.cache.comp, tasks.StartInfo{
			ParentID: trans.RecvTaskID,
			Kind:     tasks.KindPipeline,
			What:     s.cache.comp.Name() + ".bank",
		})
	}

	if spec.BankLatency > 0 {
		next.BankPipelines[s.bankID].Push(transIdx)
	} else {
		// Bypass pipeline: put directly in post-pipeline buffer
		next.BankPostPipelineBufs[s.bankID].Push(transIdx)
	}
}

// finishBank closes the transaction's current bank subtask and records the bank
// access as work on its req_in, so the bank-pipeline traversal renders as a
// child bar paired with a work milestone (per the tracing coverage principles).
func (s *bankStage) finishBank(trans *transactionState) {
	if trans.hasReqMeta() {
		s.cache.comp.TaskTracker().AddMilestone(tasks.Milestone{
			TaskID: trans.RecvTaskID,
			Kind:   tasks.MilestoneKindWork,
			What:   s.cache.comp.Name() + ".bank",
		})
	}
	if trans.BankPID != 0 {
		s.cache.comp.TaskTracker().EndTask(trans.BankPID)
		trans.BankPID = 0
	}
}

// finalizeTrans completes the bank visit of one transaction that has left the
// bank pipeline, and reports whether it did. An entry whose destination has no
// room is passed over for a younger one, within BankIssueWindow entries or
// the whole queue when the window is zero. The window is never narrower than
// BankWidth, so the up to BankWidth-1 evictions in flight cannot hide a fill.
func (s *bankStage) finalizeTrans() bool {
	next := &s.cache.comp.State
	postBuf := &next.BankPostPipelineBufs[s.bankID]
	finalized := false

	window := s.cache.comp.Spec.BankIssueWindow
	if window == 0 {
		window = postBuf.Size()
	}

	cache.ScanWindow(postBuf, window, func(_, idx int) cache.ScanVerdict {
		if finalized {
			return cache.ScanStop
		}

		if !s.finalize(idx, &next.Transactions[idx]) {
			return cache.ScanSkip
		}

		finalized = true

		return cache.ScanTake
	})

	return finalized
}

func (s *bankStage) finalize(idx int, trans *transactionState) bool {
	switch trans.Action {
	case bankReadHit:
		return s.finalizeReadHit(idx, trans)
	case bankWriteHit:
		return s.finalizeWriteHit(idx, trans)
	case bankWriteFetched, bankInstallForwarded:
		return s.finalizeBankWriteFetched(idx, trans)
	case bankEvictAndFetch, bankEvictAndWrite, bankEvict:
		return s.finalizeBankEviction(idx, trans)
	default:
		panic("bank action not supported")
	}
}

func (s *bankStage) finalizeReadHit(transIdx int, trans *transactionState) bool {
	if !s.cache.topPort().CanSend() {
		return false
	}

	spec := s.cache.comp.Spec
	next := &s.cache.comp.State

	addr := trans.ReadAddress
	_, offset := getCacheLineID(addr, spec.Log2BlockSize)
	nextBlock := &next.DirectoryState.Sets[trans.BlockSetID].Blocks[trans.BlockWayID]

	data := s.cache.storage.Read(
		nextBlock.CacheAddress+offset, trans.ReadAccessByteSize)

	trans.Removed = true

	next.BankInflightTransCounts[s.bankID]--

	nextBlock.ReadCount--

	dataReady := messaging.Msg{Payload: memprotocol.DataReadyRsp{
		Data: data},
		ID:    s.cache.comp.NewID(),
		Src:   s.cache.topPort().AsRemote(),
		Dst:   trans.ReadMeta.Src,
		RspTo: trans.ReadMeta.ID,

		TrafficBytes: len(data) + 4,
	}

	s.cache.topPort().Send(dataReady)

	s.finishBank(trans)
	s.cache.comp.TaskTracker().EndReqIn(trans.RecvTaskID)

	return true
}

func (s *bankStage) finalizeWriteHit(transIdx int, trans *transactionState) bool {
	if !s.cache.topPort().CanSend() {
		return false
	}

	spec := s.cache.comp.Spec
	next := &s.cache.comp.State

	addr := trans.WriteAddress
	_, offset := getCacheLineID(addr, spec.Log2BlockSize)
	nextBlock := &next.DirectoryState.Sets[trans.BlockSetID].Blocks[trans.BlockWayID]

	dirtyMask := s.writeData(nextBlock, trans, offset, spec.Log2BlockSize)

	nextBlock.IsValid = true
	nextBlock.IsLocked = false
	if spec.SameLineWriteHitInterval > 0 {
		slot := &next.WriteHits[trans.BlockSetID*spec.NumWays+trans.BlockWayID]
		// Full-line misses also finish here, but hold an exclusive lock.
		if slot.Pending > 0 {
			slot.Pending--
			nextBlock.IsLocked = slot.Pending > 0
		}
	}
	nextBlock.IsDirty = true
	nextBlock.DirtyMask = dirtyMask

	trans.Removed = true

	next.BankInflightTransCounts[s.bankID]--

	done := messaging.Msg{Payload: memprotocol.WriteDoneRsp{},
		ID:           s.cache.comp.NewID(),
		Src:          s.cache.topPort().AsRemote(),
		Dst:          trans.WriteMeta.Src,
		RspTo:        trans.WriteMeta.ID,
		TrafficBytes: 4,
	}

	s.cache.topPort().Send(done)

	s.finishBank(trans)
	s.cache.comp.TaskTracker().EndReqIn(trans.RecvTaskID)

	return true
}

func (s *bankStage) writeData(
	block *cache.BlockState,
	trans *transactionState,
	offset uint64,
	log2BlockSize uint64,
) []bool {
	data := s.cache.storage.Read(
		block.CacheAddress, 1<<log2BlockSize)

	dirtyMask := block.DirtyMask
	if dirtyMask == nil {
		dirtyMask = make([]bool, 1<<log2BlockSize)
	}

	for i := 0; i < len(trans.WriteData); i++ {
		if trans.WriteDirtyMask == nil || trans.WriteDirtyMask[i] {
			index := offset + uint64(i)
			data[index] = trans.WriteData[i]
			dirtyMask[index] = true
		}
	}

	s.cache.storage.Write(block.CacheAddress, data)

	return dirtyMask
}

func (s *bankStage) finalizeBankWriteFetched(
	transIdx int,
	trans *transactionState,
) bool {
	next := &s.cache.comp.State
	mshrBuf := &next.MSHRStageBuf

	nextBlock := &next.DirectoryState.Sets[trans.BlockSetID].Blocks[trans.BlockWayID]
	if trans.Action == bankInstallForwarded {
		// The reservation already set IsValid. Never resurrect a line
		// invalidated while paused after its read completed.
		trans.Removed = true
	} else {
		if !mshrBuf.CanPush() {
			return false
		}
		mshrBuf.Push(transIdx)
		nextBlock.IsValid = true
	}
	s.cache.storage.Write(nextBlock.CacheAddress, trans.MSHRData)
	nextBlock.IsLocked = false

	next.BankInflightTransCounts[s.bankID]--

	s.finishBank(trans)

	return true
}

func (s *bankStage) finalizeBankEviction(
	transIdx int,
	trans *transactionState,
) bool {
	spec := s.cache.comp.Spec
	next := &s.cache.comp.State
	wbBuf := &next.WriteBufferBuf

	if !wbBuf.CanPush() {
		return false
	}

	data := s.cache.storage.Read(
		trans.VictimCacheAddress, 1<<spec.Log2BlockSize)

	trans.EvictingData = data

	switch trans.Action {
	case bankEvict:
		trans.Action = writeBufferFlush
	case bankEvictAndFetch:
		trans.Action = writeBufferEvictAndFetch
	case bankEvictAndWrite:
		trans.Action = writeBufferEvictAndWrite
	default:
		panic("unsupported action")
	}

	// EvictingList stays set until the lower-memory WriteDoneRsp for this
	// eviction lands in writeBufferStage.processWriteDoneRsp. Releasing it
	// earlier would let the directory issue a fresh fetch for the same line
	// while the dirty write-back is still in flight, allowing stale lower-
	// memory data to be returned.

	wbBuf.Push(transIdx)

	next.BankInflightTransCounts[s.bankID]--
	next.BankDownwardInflightTransCounts[s.bankID]--

	s.finishBank(trans)

	return true
}

package l2cache

import (
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
)

type mshrStage struct {
	cache *pipelineMW
}

func (s *mshrStage) Tick() bool {
	next := &s.cache.comp.State

	if next.HasProcessingMSHREntry {
		return s.processOneReq()
	}

	mshrBuf := &next.MSHRStageBuf

	if mshrBuf.Size() == 0 {
		return false
	}

	transIdx, _ := mshrBuf.Pop()
	trans := &next.Transactions[transIdx]
	next.HasProcessingMSHREntry = true
	next.ProcessingMSHREntryIdx = transIdx

	// Copy data into local state fields for processing
	_ = trans

	return s.processOneReq()
}

func (s *mshrStage) Reset() {
	next := &s.cache.comp.State
	next.HasProcessingMSHREntry = false
	next.ProcessingMSHREntryIdx = 0
	next.MSHRStageBuf.Clear()
}

func (s *mshrStage) processOneReq() bool {
	if !s.cache.topPort().CanSend() {
		return false
	}

	next := &s.cache.comp.State
	processingTrans := &next.Transactions[next.ProcessingMSHREntryIdx]

	if len(processingTrans.MSHRTransactionIndices) == 0 {
		next.HasProcessingMSHREntry = false
		return true
	}

	transIdx := processingTrans.MSHRTransactionIndices[0]

	// Verify the transaction is still in the transaction list and not removed
	var trans *transactionState
	if transIdx >= 0 && transIdx < len(next.Transactions) {
		t := &next.Transactions[transIdx]
		if !t.Removed {
			trans = t
		}
	}

	transactionPresent := trans != nil && s.findTransaction(transIdx)

	spec := s.cache.comp.Spec

	if transactionPresent {
		next.Transactions[transIdx].Removed = true

		if trans.HasRead {
			s.respondRead(trans, processingTrans.MSHRData, spec.Log2BlockSize)
		} else {
			s.respondWrite(trans)
		}

		processingTrans.MSHRTransactionIndices = processingTrans.MSHRTransactionIndices[1:]
		if len(processingTrans.MSHRTransactionIndices) == 0 {
			next.HasProcessingMSHREntry = false
		}

		return true
	}

	processingTrans.MSHRTransactionIndices = processingTrans.MSHRTransactionIndices[1:]
	if len(processingTrans.MSHRTransactionIndices) == 0 {
		next.HasProcessingMSHREntry = false
	}

	return true
}

func (s *mshrStage) respondRead(
	trans *transactionState,
	data []byte,
	log2BlockSize uint64,
) {
	_, offset := getCacheLineID(trans.ReadAddress, log2BlockSize)
	respondData := data[offset : offset+trans.ReadAccessByteSize]
	dataReady := messaging.Msg{Payload: memprotocol.DataReadyRsp{
		Data: respondData},
		ID:    s.cache.comp.NewID(),
		Src:   s.cache.topPort().AsRemote(),
		Dst:   trans.ReadMeta.Src,
		RspTo: trans.ReadMeta.ID,

		TrafficBytes: len(respondData) + 4,
	}

	s.cache.topPort().Send(dataReady)

	// This request waited for the fetched line to be written into the bank by
	// the fetcher and resolved through this MSHR stage. It never visited the
	// bank itself (only the fetcher did), so that wait is a dependency, not its
	// own work — record it so the interval since the fill-data milestone is not
	// an unexplained tail before the response.
	s.cache.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: trans.RecvTaskID,
		Kind:   tasks.MilestoneKindDependency,
		What:   s.cache.comp.Name() + ".fill",
	})
	s.cache.comp.TaskTracker().EndReqIn(trans.RecvTaskID)
}

func (s *mshrStage) respondWrite(trans *transactionState) {
	writeDoneRsp := messaging.Msg{Payload: memprotocol.WriteDoneRsp{},
		ID:           s.cache.comp.NewID(),
		Src:          s.cache.topPort().AsRemote(),
		Dst:          trans.WriteMeta.Src,
		RspTo:        trans.WriteMeta.ID,
		TrafficBytes: 4,
	}

	s.cache.topPort().Send(writeDoneRsp)

	// See respondRead: the wait for the fetched line to land in the bank and
	// resolve through this MSHR stage is a dependency on the fetcher, not this
	// request's own bank work.
	s.cache.comp.TaskTracker().AddMilestone(tasks.Milestone{
		TaskID: trans.RecvTaskID,
		Kind:   tasks.MilestoneKindDependency,
		What:   s.cache.comp.Name() + ".fill",
	})
	s.cache.comp.TaskTracker().EndReqIn(trans.RecvTaskID)
}

func (s *mshrStage) findTransaction(transIdx int) bool {
	next := &s.cache.comp.State
	if transIdx < 0 || transIdx >= len(next.Transactions) {
		return false
	}
	return !next.Transactions[transIdx].Removed
}

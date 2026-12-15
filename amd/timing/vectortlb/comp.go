// Adapted from Akita mem/vm/tlb. Copyright (c) 2017 Yifan Sun. See LICENSE.

// Package vectortlb models ordered vector translations. Each miss reserves
// a way at issue. A repeated lookup stalls the head until the fill and replay.
package vectortlb

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/mem/vm/lruset"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/queueing"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// Spec contains immutable configuration for the TLB.
type Spec struct {
	// Translation routing configuration.
	Bottom mem.AddressMapper `json:"bottom"`

	Freq           timing.Freq `json:"freq"`
	NumSets        int         `json:"num_sets"`
	NumWays        int         `json:"num_ways"`
	Log2PageSize   uint64      `json:"log2_page_size"`
	NumReqPerCycle int         `json:"num_req_per_cycle"`
	NumMSHREntries int         `json:"num_mshr_entries"`
	Latency        int         `json:"latency"`

	// LookupWidth limits independent lookups after the input pipeline. Zero uses
	// NumReqPerCycle, which continues to size the pipeline and its queue.
	LookupWidth int `json:"lookup_width"`
	// MissIssueInterval is the minimum spacing in cycles between successful
	// downstream requests. Zero keeps the full downstream issue width.
	MissIssueInterval int `json:"miss_issue_interval"`
	// ReplayLatency delays a stalled lookup after its pending miss returns.
	ReplayLatency int `json:"replay_latency"`
}

// pageSize returns the size of a page, 2^Log2PageSize bytes.
func (s Spec) pageSize() uint64 {
	return 1 << s.Log2PageSize
}

// Ports holds the TLB's ports.
type Ports struct {
	// Top receives translation requests and returns their responses.
	Top messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol.responder"`

	// Bottom sends translation requests for misses to the next level.
	Bottom messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol.requester"`

	// Control receives enable, pause, drain, flush, and reset commands.
	Control messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memcontrolprotocol.responder"`
}

// middlewares holds the TLB's behavior, run in field order every cycle.
type middlewares struct {
	// Ctrl handles control commands.
	Ctrl *ctrlMiddleware

	// TLB looks up translations, tracks misses, and responds.
	TLB *tlbMiddleware
}

// Resources is empty; routing configuration belongs to Spec.
type Resources struct{}

const (
	tlbStateEnable = "enable"
	tlbStatePause  = "pause"
	tlbStateDrain  = "drain"
)

// state contains mutable runtime data for the TLB.
type state struct {
	NextMiss           timing.VTimeInPicoSec                      `json:"next_miss"`
	WaitingForFill     bool                                       `json:"waiting_for_fill"`
	ReplayAt           timing.VTimeInPicoSec                      `json:"replay_at"`
	TLBState           string                                     `json:"tlb_state"`
	PendingDrainRsp    bool                                       `json:"pending_drain_rsp"`
	CurrentCmdID       uint64                                     `json:"current_cmd_id"`
	CurrentCmdSrc      messaging.RemotePort                       `json:"current_cmd_src"`
	Sets               []setState                                 `json:"sets"`
	MSHREntries        []mshrEntryState                           `json:"mshr_entries"`
	HasRespondingMSHR  bool                                       `json:"has_responding_mshr"`
	RespondingMSHRData mshrEntryState                             `json:"responding_mshr_data"`
	Pipeline           queueing.FastPipeline[pipelineTLBReqState] `json:"pipeline"`
	BufferItems        queueing.Buffer[pipelineTLBReqState]       `json:"buffer_items"`
}

// blockState is a serializable representation of an internal block.
type blockState struct {
	Page  vm.Page `json:"page"`
	WayID int     `json:"way_id"`
}

// setState is the serializable representation of one TLB set.
type setState struct {
	Blocks []blockState `json:"blocks"`
	LRU    lruset.Set   `json:"lru"`
}

// mshrEntryState is a serializable representation of an mshrEntry.
type mshrEntryState struct {
	SendTaskID uint64 `json:"send_task_id"`

	PID     vm.PID              `json:"pid"`
	VAddr   uint64              `json:"vaddr"`
	Request pipelineTLBReqState `json:"request"`
	FetchID uint64              `json:"fetch_id"`
	Page    vm.Page             `json:"page"`

	// Fault is set when the translation fetched for the entry faulted. A
	// fault response is forwarded to the requests but never filled.
	Fault bool `json:"fault"`
}

// Matches reports whether the MSHR entry has the given PID and virtual address.
func (e mshrEntryState) Matches(pid vm.PID, addr uint64) bool {
	return e.PID == pid && e.VAddr == addr
}

// pipelineTLBReqState is a serializable pipeline item. PipelineTaskID is the ID
// of the tracing pipeline subtask opened (as a child of req_in) when the request
// enters the pipeline at retrieve and closed when it is popped at lookup.
type pipelineTLBReqState struct {
	// Only requests admitted together can share a resident lookup.
	AdmittedAt timing.VTimeInPicoSec `json:"admitted_at"`
	RecvTaskID uint64                `json:"recv_task_id"`

	Msg            messaging.Msg `json:"msg"`
	PipelineTaskID uint64        `json:"pipeline_task_id"`
}

func setLookup(s *setState, pid vm.PID, vAddr uint64) (wayID int, page vm.Page, found bool) {
	key := lruset.KeyString(uint64(pid), vAddr)
	wayID, ok := s.LRU.Lookup(key)
	if !ok {
		return 0, vm.Page{}, false
	}
	block := s.Blocks[wayID]
	return block.WayID, block.Page, true
}

func setUpdate(s *setState, wayID int, page vm.Page) {
	block := &s.Blocks[wayID]
	oldKey := lruset.KeyString(uint64(block.Page.PID), block.Page.VAddr)
	block.Page = page
	newKey := lruset.KeyString(uint64(page.PID), page.VAddr)
	s.LRU.UpdateKey(wayID, oldKey, newKey)
}

func setVisit(s *setState, wayID int) {
	s.LRU.Visit(wayID)
}

func initSets(numSets, numWays int) []setState {
	sets := make([]setState, numSets)
	for i := 0; i < numSets; i++ {
		s := setState{
			Blocks: make([]blockState, numWays),
			LRU:    lruset.MakeSet(numWays),
		}
		for j := 0; j < numWays; j++ {
			s.Blocks[j] = blockState{WayID: j}
		}
		sets[i] = s
	}
	return sets
}

// Comp is the TLB component.
type Comp = ticking.Component[Spec, state, Resources, Ports, middlewares]

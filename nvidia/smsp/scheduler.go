package smsp

import (
	"fmt"
	"sort"

	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

type WarpStatus int

// SMSPSchedulerIssueSpeed is how many warp instructions an SMSP issues per
// cycle. An H100 SM sub-partition has one warp scheduler that dispatches one
// instruction per cycle.
const SMSPSchedulerIssueSpeed = 1

const SMSPSchedulerIssuepolicy = "FCFS" // "ROUND_ROBIN" or "FCFS"

const (
	WarpStatusReady WarpStatus = iota
	WarpStatusWaiting
	WarpStatusRunning
)

type SMSPWarpUnit struct {
	ID                   uint64
	Trace                trace.WarpRef
	InstructionCount     uint64
	Status               WarpStatus
	UnfinishedInstsCount uint64
	NextIssueInstIndex   uint64
	InFlightPipelines    []PipelineInstance
	Scoreboard           Scoreboard
	// AtBarrier is set when the warp issues a BAR.SYNC and cleared when the
	// SM releases the barrier of its thread block; the warp issues nothing
	// in between.
	AtBarrier bool
	// PendingSharedStores counts the warp's shared stores in flight; its
	// shared loads wait for them.
	PendingSharedStores int
}

type IssueDecision struct {
	WarpUnit *SMSPWarpUnit
	Pipeline *PipelineInstance
}

type SMSPSWarpScheduler struct {
	WarpUnits      []SMSPWarpUnit
	NextIssueIndex int
	NextWarpID     uint64
}

func NewSMSPScheduler() *SMSPSWarpScheduler {
	return &SMSPSWarpScheduler{
		WarpUnits:      []SMSPWarpUnit{},
		NextIssueIndex: 0,
	}
}

func isMemoryPipeStage(stageName string) bool {
	return stageName == "MemoryPipeRead" || stageName == "MemoryPipeWrite"
}

func regsToNames(inst *trace.InstructionTrace) (srcRegs []string, dstRegs []string) {
	srcRegs = make([]string, 0, len(inst.SrcRegs))
	dstRegs = make([]string, 0, len(inst.DestRegs))

	for _, r := range inst.SrcRegs {
		srcRegs = append(srcRegs, r.Name)
	}
	for _, r := range inst.DestRegs {
		dstRegs = append(dstRegs, r.Name)
	}

	return srcRegs, dstRegs
}

func (wu *SMSPWarpUnit) HasMoreToIssue() bool {
	return wu.NextIssueInstIndex < wu.InstructionCount
}

func (wu *SMSPWarpUnit) NextInstruction(store *trace.Store) *trace.InstructionTrace {
	if !wu.HasMoreToIssue() {
		return nil
	}
	return &store.Warp(wu.Trace).Instructions[wu.NextIssueInstIndex]
}

func (wu *SMSPWarpUnit) updateStatus() {
	switch {
	case wu.HasMoreToIssue():
		wu.Status = WarpStatusReady
	case len(wu.InFlightPipelines) > 0:
		wu.Status = WarpStatusRunning
	default:
		wu.Status = WarpStatusRunning
	}
}

func (s *SMSPSWarpScheduler) issueWarps(resourcePool *ResourcePool, store *trace.Store) []*IssueDecision {
	issued := []*IssueDecision{}
	startIndex := s.NextIssueIndex
	totalWarps := len(s.WarpUnits)
	checked := 0

	for ; len(issued) < SMSPSchedulerIssueSpeed && checked < totalWarps; checked++ {
		wu := &s.WarpUnits[(startIndex+checked)%totalWarps]
		if pipe := wu.tryIssue(resourcePool, store); pipe != nil {
			issued = append(issued, &IssueDecision{WarpUnit: wu, Pipeline: pipe})
		}
	}

	if totalWarps > 0 {
		s.NextIssueIndex = nextIssueIndex(startIndex+checked, totalWarps)
	}

	return issued
}

// tryIssue issues the next instruction of the warp and returns its pipeline,
// or nil if the warp has to wait.
func (wu *SMSPWarpUnit) tryIssue(resourcePool *ResourcePool, store *trace.Store) *PipelineInstance {
	if wu.UnfinishedInstsCount == 0 || !wu.HasMoreToIssue() || wu.AtBarrier {
		return nil
	}

	inst := wu.NextInstruction(store)
	pipe := NewPipelineInstance(inst, wu)

	stage := pipe.CurrentStage()
	if stage == nil || wu.Scoreboard.HasConflict(pipe.SrcRegs, pipe.DstRegs) {
		return nil
	}

	if pipe.SharedLoad && wu.PendingSharedStores > 0 {
		return nil
	}

	if resourcePool.Busy(stage.Def.Unit) || !resourcePool.Reserve(stage.Def.Unit) {
		return nil
	}

	resourcePool.Occupy(stage.Def.Unit, IssueInterval(inst.OpCode.String()))

	if pipe.SharedStore {
		wu.PendingSharedStores++
	}

	if pipe.Barrier {
		wu.AtBarrier = true
	}

	wu.Scoreboard.MarkIssued(pipe.SrcRegs, pipe.DstRegs)
	wu.InFlightPipelines = append(wu.InFlightPipelines, *pipe)
	wu.NextIssueInstIndex++
	wu.updateStatus()

	return &wu.InFlightPipelines[len(wu.InFlightPipelines)-1]
}

// nextIssueIndex returns the warp that the next cycle looks at first; end is
// the index after the last warp checked in this cycle.
func nextIssueIndex(end, totalWarps int) int {
	switch SMSPSchedulerIssuepolicy {
	case "ROUND_ROBIN":
		return end % totalWarps
	case "FCFS":
		return 0
	default:
		panic("unsupported issue policy")
	}
}

func (s *SMSPSWarpScheduler) insertWarp(ref trace.WarpRef, store *trace.Store) bool {
	warp := store.Warp(ref)
	s.NextWarpID++
	newWarpUnit := SMSPWarpUnit{
		ID:                   s.NextWarpID,
		Trace:                ref,
		InstructionCount:     warp.InstructionsCount(),
		Status:               WarpStatusReady,
		UnfinishedInstsCount: warp.InstructionsCount(),
		NextIssueInstIndex:   0,
		InFlightPipelines:    []PipelineInstance{},
		Scoreboard:           *NewScoreboard(),
	}
	if len(warp.Instructions) == 0 {
		panic(fmt.Sprintf("warp (ID: %d) has no instructions", warp.ID))
	}

	s.WarpUnits = append(s.WarpUnits, newWarpUnit)
	return true
}

func (s *SMSPSWarpScheduler) insertWarps(warps []trace.WarpRef, store *trace.Store) bool {
	for _, warp := range warps {
		s.insertWarp(warp, store)
	}
	return true
}

func (s *SMSPSWarpScheduler) isEmpty() bool {
	return len(s.WarpUnits) == 0
}

// Warp IDs increase on insertion and retirement preserves slice order. Search
// the current canonical slice; no pointer or derived index survives a restore.
func (s *SMSPSWarpScheduler) warp(id uint64) *SMSPWarpUnit {
	i := sort.Search(len(s.WarpUnits), func(i int) bool { return s.WarpUnits[i].ID >= id })
	if i == len(s.WarpUnits) || s.WarpUnits[i].ID != id {
		panic(fmt.Sprintf("unknown resident warp %d", id))
	}
	return &s.WarpUnits[i]
}

// Instructions issue in trace order, and pipeline retirement is stable.
func (s *SMSPSWarpScheduler) pipeline(ref PipelineRef) *PipelineInstance {
	w := s.warp(ref.WarpID)
	i := sort.Search(len(w.InFlightPipelines), func(i int) bool {
		return w.InFlightPipelines[i].InstIndex >= ref.InstIndex
	})
	if i == len(w.InFlightPipelines) || w.InFlightPipelines[i].InstIndex != ref.InstIndex {
		panic(fmt.Sprintf("unknown pipeline %v", ref))
	}
	return &w.InFlightPipelines[i]
}

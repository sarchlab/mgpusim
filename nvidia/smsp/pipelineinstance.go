package smsp

import (
	"strings"

	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

type Stage struct {
	Def  StageDef
	Left int
}

// One PipelineInstance represents one issued instruction.
type PipelineInstance struct {
	WarpID                uint64
	InstIndex             uint64
	Stages                []Stage
	InstructionOpcode     string
	SrcRegs               []string
	DstRegs               []string
	PC                    int // current active stage index
	OperandReadStageIndex int
	Done                  bool
	SrcRegsReleased       bool
	DstRegsReleased       bool
	// SharedMem marks a shared-memory access of SharedWavefronts bank
	// cycles; SharedLoad and SharedStore say whether it reads and writes.
	SharedMem        bool
	SharedLoad       bool
	SharedStore      bool
	SharedWavefronts int
	// MemReqs is the address and byte size of each request of a global
	// access, one per cache line it touches; MemReqsSent of them have been
	// sent and MemReqsPending have not been answered yet.
	MemReqs        []MemReq
	MemReqsSent    int
	MemReqsPending int
	// Barrier marks a BAR.SYNC: after it issues, the warp waits until every
	// warp of its thread block has reached the barrier.
	Barrier bool
}

func NewPipelineInstance(inst *trace.InstructionTrace, warp *SMSPWarpUnit) *PipelineInstance {
	tpl := getPipelineStages(inst.OpCode.String())
	if inst.Mask == 0 && tpl.accessesMemory() {
		tpl = issueOnly(tpl.Opcode, UnitLdSt, 1)
	}

	stages := make([]Stage, len(tpl.Stages))
	for i, s := range tpl.Stages {
		stages[i] = Stage{Def: s, Left: s.Cycles}
	}

	srcRegs, dstRegs := regsToNames(inst)
	p := &PipelineInstance{
		WarpID:            warp.ID,
		InstIndex:         warp.NextIssueInstIndex,
		Stages:            stages,
		InstructionOpcode: tpl.Opcode,
		SrcRegs:           srcRegs,
		DstRegs:           dstRegs,
		PC:                0,
		Done:              false,
		Barrier:           IsBarrierOpcode(inst.OpCode.String()),
	}
	for _, st := range tpl.Stages {
		if st.Name == sharedMemStageName {
			op := strings.ToUpper(inst.OpCode.String())
			p.SharedMem = true
			p.SharedLoad = IsSharedLoadOpcode(op)
			p.SharedStore = IsSharedStoreOpcode(op)
			p.SharedWavefronts = max(inst.SharedWavefronts, 1)
		}
	}
	p.advanceToNextActiveStage()
	p.OperandReadStageIndex = p.PC
	return p
}

// SetSharedMemLatency makes the shared-memory stage end latency cycles after
// issue (the issue cycle included).
func (p *PipelineInstance) SetSharedMemLatency(latency int) {
	for i := range p.Stages {
		if p.Stages[i].Def.Name == sharedMemStageName {
			p.Stages[i].Left = max(latency-1, 1)
		}
	}
}

func (p *PipelineInstance) advanceToNextActiveStage() {
	for p.PC < len(p.Stages) && p.Stages[p.PC].Left == 0 {
		p.PC++
	}
	if p.PC >= len(p.Stages) {
		p.Done = true
	}
}

func (p *PipelineInstance) CurrentStage() *Stage {
	if p.Done || p.PC < 0 || p.PC >= len(p.Stages) {
		return nil
	}
	return &p.Stages[p.PC]
}

func (p *PipelineInstance) IsMemoryPipeline() bool {
	stage := p.CurrentStage()
	return stage != nil && isMemoryPipeStage(stage.Def.Name)
}

func (p *PipelineInstance) ReadyToReleaseSrcRegs() bool {
	if p.SrcRegsReleased {
		return false
	}
	if p.Done {
		return true
	}
	if p.IsMemoryPipeline() {
		return false
	}
	return p.PC != p.OperandReadStageIndex
}

func (p *PipelineInstance) MarkSrcRegsReleased() {
	p.SrcRegsReleased = true
}

func (p *PipelineInstance) MarkDstRegsReleased() {
	p.DstRegsReleased = true
}

func (p *PipelineInstance) MarkMemoryRequestSent() {
	stage := p.CurrentStage()
	if stage == nil || !isMemoryPipeStage(stage.Def.Name) {
		panic("MarkMemoryRequestSent called for non-memory pipeline")
	}
	if stage.Left != 2 {
		panic("memory pipeline should have Left == 2 before request is sent")
	}
	stage.Left = 1
}

func (p *PipelineInstance) MarkMemoryResponseReady() {
	stage := p.CurrentStage()
	if stage == nil || !isMemoryPipeStage(stage.Def.Name) {
		panic("MarkMemoryResponseReady called for non-memory pipeline")
	}
	if stage.Left == 0 {
		return
	}
	if stage.Left != 1 {
		panic("memory pipeline should have Left == 1 when response returns")
	}
	stage.Left = 0
	p.advanceToNextActiveStage()
}

// MemReq is one cache-line request of a global access. Sectors is 0 when the
// access uses every 32-byte sector from Address on; otherwise bit i says
// whether it uses the i-th one. Writes leave the unused sectors alone; reads
// ignore Sectors, because a cache fetches the whole line anyway.
type MemReq struct {
	Address  uint64
	ByteSize uint64
	Sectors  uint64
}

// Memory instructions are progressed by explicit request/response handling.
func (p *PipelineInstance) Tick() bool {
	if p.Done {
		return true
	}

	stage := p.CurrentStage()
	if stage == nil {
		p.Done = true
		return true
	}

	if isMemoryPipeStage(stage.Def.Name) {
		return false
	}

	stage.Left--
	if stage.Left < 0 {
		panic("pipeline stage left cycles went negative")
	}

	if stage.Left == 0 {
		p.PC++
		p.advanceToNextActiveStage()
	}

	return true
}

// PipelineRef identifies an issued instruction independently of slice storage.
// Request queues retain this value when resident warps or pipelines move.
type PipelineRef struct {
	WarpID    uint64
	InstIndex uint64
}

func (p *PipelineInstance) Ref() PipelineRef { return PipelineRef{p.WarpID, p.InstIndex} }

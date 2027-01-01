package cu

import (
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/queueing"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

type InstructionState struct {
	ID, PC uint64
	Raw    []byte
	// Owner is the generation-bearing local wave slot. ExecutionPending spans
	// issue through execution completion, including the final memory response.
	Owner            waveHandle
	ExecutionPending bool
}
type WaveState struct {
	RegionCandidate     regionCandidate
	AtomicPackets       []atomicPacket
	CoherentIssue       struct{ Inst, Remaining uint64 } // active through the final ordered VMEM reply
	SleepUntil          timing.VTimeInPicoSec            // wake time of an issued S_SLEEP
	VectorReadVisibleAt timing.VTimeInPicoSec            // zero-count wait must observe all completed reads
	VectorIssuedAt      timing.VTimeInPicoSec            // issue of its latest vector memory instruction
	ID                  uint64
	Generation          uint32
	Group, Index        int
	StopFetch           bool
	Execution           wavefront.ExecutionState
	HasScoreboard       bool
	Scoreboard          Scoreboard
	Issue               IssueTimingState
}
type WorkGroupState struct {
	InstructionTranslation instructionTranslation
	Occupied               bool
	Raw                    kernels.WorkGroupValue
	Request                messaging.Msg
	LDS                    []byte
	Waves                  []waveHandle
}
type FetchState struct {
	Req           messaging.Msg
	WF            waveHandle
	Address, Task uint64
	// Returned instruction bytes waiting for an earlier block of this stream.
	Data []byte
	// Epoch is the wavefront's fetch stream this request belongs to.
	Epoch uint64
	// Prefetch marks a line read ahead into the instruction cache; its data
	// is dropped when it returns. A prefetch has no WF: it keeps no
	// wavefront waiting.
	Prefetch bool
}
type ScalarAccessState struct {
	Req          messaging.Msg
	WF           waveHandle
	Inst         uint64
	Register     insts.RegType
	VectorLane   int  // lane + 1 for individual coherent vector accesses
	ScalarPacket bool // a one-dword SMEM packet, including posted operations
}
type LaneState struct {
	Lane     int
	Register insts.RegType
	Count    int
	Offset   uint64
}
type VectorAccessState struct {
	LDSBase     uint32 // M0 captured at issue for direct LDS reads
	Read, Write messaging.Msg
	WF          waveHandle
	Inst        uint64
	Lanes       []LaneState
	// L1TagTiming charges this read at the tag banks instead of the CU.
	L1TagTiming bool
}
type DecoderState struct {
	ToDecode      []waveHandle
	Decoded, Idle bool
	Tasks         map[uint64]uint64
	Done          map[uint64]bool
}
type StageState struct {
	Read, Exec, Write waveHandle
	Cycles            int
	Idle              bool
}
type ScalarUnitState struct {
	Stages StageState
	Reads  []messaging.Msg
	// Tasks holds scalar address/read-request issue subtasks until admission.
	Tasks map[uint64]uint64
}
type SchedulerState struct {
	Internal, Barrier    []waveHandle
	NoProgress, LastSIMD int
}
type VectorUnitState struct {
	Instructions, Transactions uint64
	Stall                      int
	Idle                       bool
	// IssueTasks holds coalescing subtasks until the first transaction is sent.
	IssueTasks           map[uint64]uint64
	Waiting              []VectorAccessState
	InstructionsPipeline queueing.FastPipeline[vectorMemInst]
	InstructionsOutput   queueing.Buffer[vectorMemInst]
	TransactionsPipeline queueing.FastPipeline[uint64]
	TransactionsOutput   queueing.Buffer[uint64]
}
type SIMDSlotState struct {
	WF     waveHandle
	Cycles int
	Task   uint64
	// Inst is the instruction in the slot. Its wavefront may already have
	// issued the next one once Released is set.
	Inst     uint64
	Released bool
}
type SIMDState struct {
	Exec   waveHandle
	Cycles int
	Task   uint64
	Idle   bool
	Slots  []SIMDSlotState
	Matrix MatrixCoreState
}

// MatrixCoreState is the latest MFMA of a SIMD's matrix core.
type MatrixCoreState struct {
	// FreeAt is when the matrix core finishes the MFMA.
	FreeAt timing.VTimeInPicoSec
	// Inst is the MFMA until it completes, and Wave is its wavefront.
	Inst uint64
	Wave waveHandle
	// First and Count are the physical vector registers the MFMA writes.
	First, Count int
}

func (s *State) Initialize(c *Comp) {
	*s = State{
		InstTasks: make(map[uint64]uint64), WFTasks: make(map[uint64]uint64),
		WGTasks: make(map[uint64]uint64), RequestTasks: make(map[uint64]uint64),
		Groups:       make([]WorkGroupState, numWfPools*c.Spec.WfPoolSize),
		Waves:        make([]WaveState, numWfPools*c.Spec.WfPoolSize),
		Instructions: make(map[uint64]InstructionState),
		WFTimes:      make(map[uint64]timing.VTimeInPicoSec), Pools: make([][]waveHandle, numWfPools),
		SRegisters: make([]byte, c.Spec.SGPRCount*4), VRegisters: make([][]byte, c.Spec.SIMDCount),
		Decoders: make([]DecoderState, 4), SIMDs: make([]SIMDState, c.Spec.SIMDCount),
	}
	for i := range s.VRegisters {
		s.VRegisters[i] = make([]byte, c.Spec.VGPRCounts[i]*4)
	}
	for i := range s.Decoders {
		s.Decoders[i].Tasks = make(map[uint64]uint64)
		s.Decoders[i].Done = make(map[uint64]bool)
	}
	s.ScalarUnit.Tasks = make(map[uint64]uint64)
	if c.Spec.Texture.enabled() {
		s.Texture.initialize(c)
		return
	}
	s.VectorUnit.IssueTasks = make(map[uint64]uint64)
	s.VectorUnit.InstructionsOutput = queueing.MakeBuffer[vectorMemInst](4 * c.Spec.SIMDCount)
	s.VectorUnit.InstructionsPipeline = queueing.MakeFastPipeline[vectorMemInst](
		c.Spec.SIMDCount, c.Spec.VecMemInstPipelineStages, c.Spec.Freq, c)
	s.VectorUnit.TransactionsOutput = queueing.MakeBuffer[uint64](max(8, c.Spec.MemPipelineBufferSize))
	s.VectorUnit.TransactionsPipeline = queueing.MakeFastPipeline[uint64](
		max(1, c.Spec.VecMemTransPipelineWidth), c.Spec.VecMemTransPipelineStages, c.Spec.Freq, c)
}

// AfterCheckpointLoad gives the decoded vector-memory pipelines their clock.
func (s *State) AfterCheckpointLoad(c *Comp) {
	if c.Spec.Texture.enabled() {
		s.Texture.TA.BindClock(c)
		s.Texture.TD.BindClock(c)
		return
	}
	s.VectorUnit.InstructionsPipeline.BindClock(c)
	s.VectorUnit.TransactionsPipeline.BindClock(c)
}

package protocol

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

// InstructionWindows carries probe-only timing tags, never translations.
// Launches see an immutable snapshot of older completed work. Completions
// return only windows touched by work in this dispatch.
type InstructionWindows []uint64

// Include collects a response in receiver-owned storage.
func (w *InstructionWindows) Include(other InstructionWindows) {
	for _, addr := range other {
		if !slices.Contains(*w, addr) {
			*w = append(*w, addr)
		}
	}
}

// WfDispatchLocation records the information about where to place the
// wavefront in a compute unit.
type WfDispatchLocation struct {
	WavefrontID uint64
	SIMDID      int
	VGPROffset  int
	SGPROffset  int
	LDSOffset   int
}

// XCDLaunch submits one strided slice of a grid. Each participating XCD
// receives the same grid and derives its stripe relative to FirstXCD.
type XCDLaunch struct {
	InstructionWindows InstructionWindows
	FirstXCD           int
	LaunchID           int
	QueueID            uint64
	PID                vm.PID
	Grid               kernels.GridBuilderState
	Preload            kernels.KernargPreload
}

// XCDDone reports local retirement, not global completion or fence release.
type XCDDone struct {
	InstructionWindows InstructionWindows
	First, Last        timing.VTimeInPicoSec
}

// MapWGReq is a request that dispatches a work-group to a compute unit.
type MapWGReq struct {
	InstructionWindows InstructionWindows
	LaunchID           int
	WorkGroup          kernels.WorkGroupValue
	PID                vm.PID
	Wavefronts         []WfDispatchLocation
}

// WGCompletionMsg notifies the dispatcher that work-groups have completed
// execution. RspToIDs carries the IDs of the MapWGReqs being responded to;
// it can acknowledge multiple MapWGReqs at once, hence a separate field
// rather than Msg.RspTo.
type WGCompletionMsg struct {
	InstructionWindows InstructionWindows
	RspToIDs           []uint64
	Timings            []WavefrontTiming
}

// WavefrontTiming replaces sampling information formerly shared by pointer.
type WavefrontTiming struct {
	WavefrontID           uint64
	IssueTime, FinishTime timing.VTimeInPicoSec
}

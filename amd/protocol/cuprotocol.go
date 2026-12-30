package protocol

import (
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

// WfDispatchLocation records the information about where to place the
// wavefront in a compute unit.
type WfDispatchLocation struct {
	WavefrontID uint64
	SIMDID      int
	VGPROffset  int
	SGPROffset  int
	LDSOffset   int
}

// XCDStartup selects the launch delay at a physical scheduler.
type XCDStartup uint8

const (
	XCDAuto XCDStartup = iota // Let a standalone HWS check residency in its own slot.
	XCDCold
	XCDReuse
	XCDSwitch
	XCDWake // Local idle while XCD 0 still sees recent device activity.
)

// XCDLaunch submits one strided slice of a grid. Each participating XCD
// receives the same grid and derives its stripe relative to FirstXCD.
type XCDLaunch struct {
	Startup   XCDStartup
	NotBefore timing.VTimeInPicoSec // Absolute end of an ongoing XCD exit.
	FirstXCD  int
	LaunchID  int
	QueueID   uint64
	PID       vm.PID
	Grid      kernels.GridBuilderState
	Preload   kernels.KernargPreload
}

// XCDDone reports local retirement, not global completion or fence release.
type XCDDone struct {
	First, Last timing.VTimeInPicoSec
}

// MapWGReq is a request that dispatches a work-group to a compute unit.
type MapWGReq struct {
	LaunchID   int
	WorkGroup  kernels.WorkGroupValue
	PID        vm.PID
	Wavefronts []WfDispatchLocation
}

// WGCompletionMsg notifies the dispatcher that work-groups have completed
// execution. RspToIDs carries the IDs of the MapWGReqs being responded to;
// it can acknowledge multiple MapWGReqs at once, hence a separate field
// rather than Msg.RspTo.
type WGCompletionMsg struct {
	RspToIDs []uint64
	Timings  []WavefrontTiming
}

// WavefrontTiming replaces sampling information formerly shared by pointer.
type WavefrontTiming struct {
	WavefrontID           uint64
	IssueTime, FinishTime timing.VTimeInPicoSec
}

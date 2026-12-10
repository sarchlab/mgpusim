package instructionpointerchase

import (
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// State is the part of the benchmark needed to continue a restored run.
type State struct {
	benchmarks.Progress
	Context          gpuruntime.Context
	Queue            gpuruntime.CommandQueue
	GPUs             []int
	Arch             arch.Type
	TargetBlocks     int
	TargetOrder      string
	CodeRegions      int
	RegionSpacing    int
	Passes           int
	UseUnifiedMemory bool
	Output           gpuruntime.Ptr
	Readback         gpuruntime.HostBuffer
}

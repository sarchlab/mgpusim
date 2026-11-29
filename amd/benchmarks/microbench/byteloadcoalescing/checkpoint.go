package byteloadcoalescing

import (
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// State is the saved continuation of the byte-load coalescing benchmark.
type State struct {
	benchmarks.Progress
	Context  gpuruntime.Context
	Queue    gpuruntime.CommandQueue
	Readback gpuruntime.HostBuffer
	GOut     gpuruntime.Ptr
	GPUs     []int
	Arch     arch.Type

	NumWaves         int
	LaneStrideBytes  int
	ReadsPerLane     int
	NonTemporal      bool
	UseUnifiedMemory bool
}

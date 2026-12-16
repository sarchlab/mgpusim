package stridedaccess

import (
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/stridedtile"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// State is the saved continuation of the strided access benchmark.
type State struct {
	benchmarks.Progress
	stridedtile.Layout
	Context  gpuruntime.Context
	Queue    gpuruntime.CommandQueue
	Readback gpuruntime.HostBuffer
	GOut     gpuruntime.Ptr
	GPUs     []int
	Arch     arch.Type

	NumWaves         int
	NumBlocks        int
	WaveLayout       string
	Sweep            string
	LaneStrideBytes  int
	ReadsPerLane     int
	LoadMode         string
	CacheSwizzle     bool
	AddressSwizzle   bool
	NonTemporal      bool
	UseUnifiedMemory bool
}

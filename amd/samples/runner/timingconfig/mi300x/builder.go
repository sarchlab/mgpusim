// Package mi300x configures the AMD Instinct MI300X timing model.
package mi300x

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/cdna"
)

// Each XCD has 19 pairs of CUs sharing instruction and scalar caches.
// The complete GPU has 8 × 19 × 2 = 304 CUs.
const (
	NumXCD               = cdna.NumXCD
	NumCUPerShaderArray  = 2
	NumShaderArrayPerXCD = 19
	NumShaderArray       = NumXCD * NumShaderArrayPerXCD
)

// Builder exposes the common CDNA configuration methods.
type Builder = cdna.Builder

// MakeBuilder returns an independent MI300X configuration.
func MakeBuilder() Builder {
	return cdna.MakeBuilder(cdna.Device{
		NumACEs: 4, QueuesPerACE: 8,
		ISA: arch.CDNA3,
		// The MI300X measurements capped the core clock at 1,680 MHz.
		Freq:                1680 * timing.MHz,
		NumCUPerShaderArray: NumCUPerShaderArray,
		NumShaderArray:      NumShaderArray,
		Log2PageSize:        21,
		// Each XCD owns 16 private slices. Their combined service rate
		// across all eight dies is 24 TB/s at 1,470 MHz and 128 B per beat.
		// 88 beats keep the dependent bank latency within 1% of 59.5 ns.
		L2CacheSize:   4 * mem.MB,
		L2Freq:        1470 * timing.MHz,
		L2BankLatency: 88,
		// Page tables use reserved frames. Scalar and atomic stores and
		// incoming RDMA bypass the private L2s.
		TrackPublishedStores: true,
		HoldGlobalBase:       true,
		// Calibrated against vector pointer chasing with 8–32 MiB working sets.
		MALLCacheSize:   256 * mem.MB,
		MALLBankLatency: 185,
		// Model the observed cold-read bandwidth with a per-channel
		// fill budget. Independent lines can issue past a busy line
		// in the directory output queue. See docs/mi300x-vector-memory.md.
		MALLMSHREntries:    44,
		MALLDirIssueWindow: 64,
		// The default simulated address range is 4 GiB. The 128 HBM
		// channels serve 64 B per beat at 580 MHz for 4.75 TB/s in total.
		DRAMSize:         4 * mem.GB,
		HBMFreq:          580 * timing.MHz,
		HBMPipelineDepth: 56,
	})
}

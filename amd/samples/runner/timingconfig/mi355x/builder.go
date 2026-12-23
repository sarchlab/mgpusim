// Package mi355x configures the AMD Instinct MI355X timing model.
package mi355x

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/cdna"
)

// Each XCD has 16 pairs of CUs, for 8 × 16 × 2 = 256 CUs.
const (
	NumXCD               = cdna.NumXCD
	NumCUPerShaderArray  = 2
	NumShaderArrayPerXCD = 16
	NumShaderArray       = NumXCD * NumShaderArrayPerXCD
)

// Builder exposes the common CDNA configuration methods.
type Builder = cdna.Builder

// MakeBuilder returns an independent MI355X configuration.
func MakeBuilder() Builder {
	return cdna.MakeBuilder(cdna.Device{
		NumACEs: 4, QueuesPerACE: 8,
		ISA: arch.CDNA4,
		// The core clock follows the normalized Tier 1/2 comparison target.
		Freq:                1875 * timing.MHz,
		NumCUPerShaderArray: NumCUPerShaderArray,
		NumShaderArray:      NumShaderArray,
		Log2PageSize:        21,
		L2CacheSize:         4 * mem.MB,
		L2Freq:              1470 * timing.MHz,
		L2BankLatency:       88,
		MALLCacheSize:       256 * mem.MB,
		MALLBankLatency:     185,
		DRAMSize:            288 * mem.GB,
		// 128 channels at 64 B per beat deliver 8 TB/s. 94 stages retain
		// the modeled 96 ns service latency to the nearest beat.
		HBMFreq:          976562500,
		HBMPipelineDepth: 94,
	})
}

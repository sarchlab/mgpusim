// Package mi300x configures the AMD Instinct MI300X timing model.
package mi300x

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/cdna"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/hws"
)

// Each of the four shader engines per XCD has five instruction and scalar
// cache groups. KFD reports one active CU in the final group of each
// nine-CU engine. NumCUPerShaderArray is the maximum, not the active count.
// Each XCD has 18 × 2 + 2 × 1 = 38 CUs, or 304 across the GPU.
const (
	NumXCD               = cdna.NumXCD
	NumCUPerShaderArray  = 2
	NumShaderArrayPerXCD = 4 * 5
	NumShaderArray       = NumXCD * NumShaderArrayPerXCD
)

// Builder exposes the common CDNA configuration methods.
type Builder = cdna.Builder

// MakeBuilder returns an independent MI300X configuration.
func MakeBuilder() Builder {
	return cdna.MakeBuilder(cdna.Device{
		NumACEs: 4, QueuesPerACE: 8,
		// HW_ID samples on MI300X visit SE 0, 1, 3, 2 in order.
		// See docs/cdna-hws.md for the placement probe and mapping.
		CUsPerSE:      [4]int{9, 10, 9, 10},
		QueueStartXCD: 6, FirstSE: 1,
		// AQL queue-order and staggered-completion probes, docs/cdna-hws.md.
		XCDTiming: cdna.XCDTiming{Pipes: 4, GlobalIdle: 130_000_000, LocalIdle: 125_000_000,
			Exit: [NumXCD]timing.VTimeInPicoSec{3_040_000, 1_829_250, 1_849_750, 1_938_625,
				1_618_375, 2_170_125, 1_788_750, 2_043_250}},
		AgentNS: [NumXCD]hws.StartupProfile{
			{Cold: 2310, Reuse: 0, Switch: 3170},
			{Cold: 20, Reuse: 10, Switch: 20},
			{Cold: 0, Reuse: 280, Switch: 0},
			{Cold: 760, Reuse: 280, Switch: 650},
			{Cold: 740, Reuse: 450, Switch: 630},
			{Cold: 860, Reuse: 440, Switch: 740},
			{Cold: 920, Reuse: 350, Switch: 845},
			{Cold: 130, Reuse: 340, Switch: 185},
		},
		SystemNS: [NumXCD]hws.StartupProfile{
			{Cold: 2270, Reuse: 0, Switch: 3155},
			{Cold: 0, Reuse: 10, Switch: 0},
			{Cold: 600, Reuse: 1020, Switch: 610},
			{Cold: 1390, Reuse: 1040, Switch: 1315},
			{Cold: 1600, Reuse: 1260, Switch: 1515},
			{Cold: 1660, Reuse: 1250, Switch: 1565},
			{Cold: 1470, Reuse: 1070, Switch: 1375},
			{Cold: 625, Reuse: 1060, Switch: 730},
		},
		// Use the scope-independent queue-history fit for legacy and unmeasured acquire scopes.
		FirstDelayNS:  [NumXCD]uint64{2440, 0, 800, 1520, 1690, 1940, 1585, 860},
		ReuseDelayNS:  [NumXCD]uint64{0, 10, 1160, 1140, 1770, 1750, 1535, 1500},
		SwitchDelayNS: [NumXCD]uint64{3280, 0, 945, 1630, 1950, 2090, 1675, 980},
		WakeDelayNS:   5000,
		ISA:           arch.CDNA3,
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

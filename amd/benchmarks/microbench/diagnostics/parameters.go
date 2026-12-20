// Package diagnostics runs the gfx942 fetch, memory and matrix issue
// probes from GPU Benchmarks. Each case launches one kernel.
package diagnostics

import (
	"fmt"
	"slices"

	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const (
	Fetch        = "instruction_fetch_interference"
	MemoryReturn = "memory_return_interference"
	Matrix       = "mfma_issue"
	Service      = "scalar_atomic_service"
	Polling      = "scalar_polling"

	waveSize  = 64
	dataWords = 4096
	seed      = 1 << 20
)

// Parameters mirror the native host of each probe.
type Parameters struct {
	Family string

	Waves                 int
	ProbeIterations       int
	InterfererState       string
	ProbeLoads, ProbeLane int
	Mode, Path            string
	Instructions, Chains  int
	Dtype                 string

	Iterations, Blocks, Sectors         int
	StartSector, SpacingSectors, Spread int
	Operation, Init                     string
}

// Validate checks the native host limits, including the address range of
// the last sector, before constructing any dispatch or allocating buffers.
func (p Parameters) Validate() error {
	switch p.Family {
	case MemoryReturn:
		return p.validateReturn()
	case Fetch:
		if p.Waves < 2 || p.Waves > 16 || p.ProbeIterations < 0 || p.ProbeIterations > 65535 ||
			(p.InterfererState != "hot" && p.InterfererState != "cold") {
			return fmt.Errorf("expected 2..16 waves, 0..65535 probe iterations and a hot or cold interferer")
		}
	case Matrix:
		if p.Waves < 1 || p.Waves > 16 || p.Instructions < 16 || p.Instructions > 65536 ||
			p.Instructions%16 != 0 || (p.Chains != 1 && p.Chains != 4) ||
			!slices.Contains([]string{"fp16", "bf16", "fp8"}, p.Dtype) {
			return fmt.Errorf("expected 1..16 waves, 16..65536 instructions in steps of 16, 1 or 4 chains and fp16, bf16 or fp8")
		}
	case Service, Polling:
		return p.validateScalar()
	default:
		return fmt.Errorf("unknown diagnostic %q", p.Family)
	}
	return nil
}

func (p Parameters) validateScalar() error {
	if p.Iterations < 1 || p.Iterations > 64 || p.Blocks < 1 || p.Blocks > 1152 ||
		p.Sectors < 1 || p.Sectors > 64 {
		return fmt.Errorf("expected 1..64 iterations, 1..1152 blocks and 1..64 sectors")
	}
	if p.Family == Polling {
		if !slices.Contains([]string{"clean", "store", "dec"}, p.Init) {
			return fmt.Errorf("polling init must be clean, store or dec")
		}
		if p.Init != "clean" && p.Blocks > 16*p.Sectors {
			return fmt.Errorf("polling after a write requires one word per wave")
		}
		return nil
	}

	if !slices.Contains([]string{"dec", "load", "add"}, p.Operation) {
		return fmt.Errorf("scalar service operation must be dec, load or add")
	}
	if p.Spread < 0 || p.Spread > 1 || p.StartSector < 0 || p.StartSector > 255 ||
		p.SpacingSectors < 1 || p.SpacingSectors > 255 ||
		p.StartSector+(p.Sectors-1)*p.SpacingSectors >= dataWords/16 {
		return fmt.Errorf("expected spread 0 or 1 and positively spaced sectors in 0..255")
	}
	return nil
}

type launch struct {
	symbol                       string
	blocks, threads, outputWords int
}

func (p Parameters) launch() launch {
	switch p.Family {
	case MemoryReturn:
		if p.Mode == "burst" {
			return launch{"return_burst", 1, waveSize, 16}
		}
		if p.Mode == "group" {
			return launch{"return_" + p.Path, 2, waveSize, 16}
		}
		return launch{"return_" + p.Path, 1, p.Waves * waveSize, 16}
	case Fetch:
		return launch{Fetch, 1, p.Waves * waveSize, p.Waves}
	case Matrix:
		symbol := fmt.Sprintf("mfma_%s_c%d", p.Dtype, p.Chains)
		return launch{symbol, 1, p.Waves * waveSize, p.Waves * waveSize * p.Chains * 4}
	case Service:
		return launch{"service_" + p.Operation, p.Blocks, waveSize, 2 * p.Blocks}
	case Polling:
		return launch{"poll_" + p.Init, p.Blocks, waveSize, 2 * p.Blocks}
	default:
		panic("invalid diagnostic")
	}
}

type instructionArgs struct {
	Out         rt.Ptr
	Count, Cold uint32
}

type scalarArgs struct {
	Data, Out                                               rt.Ptr
	Iterations, Sectors, Start, Spacing, Spread, Reciprocal uint32
}

func (p Parameters) scalarLayout() (start, spacing, spread int) {
	if p.Family == Polling {
		return 0, 1, 1
	}
	return p.StartSector, p.SpacingSectors, p.Spread
}

func (p Parameters) arguments(data, out rt.Ptr) any {
	switch p.Family {
	case MemoryReturn:
		args := &returnArgs{Data: data, Out: out, Loads: uint32(p.ProbeLoads), Lane: uint32(p.ProbeLane)}
		if p.InterfererState == "cold" {
			args.Cold = 1
		}
		if p.Mode == "group" {
			args.Group = 1
		}
		return args
	case Fetch:
		args := &instructionArgs{Out: out, Count: uint32(p.ProbeIterations)}
		if p.InterfererState == "cold" {
			args.Cold = 1
		}
		return args
	case Matrix:
		return &instructionArgs{Out: out, Count: uint32(p.Instructions)}
	default:
		start, spacing, spread := p.scalarLayout()
		// The wave index divided by 16 is at most 71. In this range an
		// upward-rounded fixed-point reciprocal gives the exact quotient.
		return &scalarArgs{Data: data, Out: out, Iterations: uint32(p.Iterations), Sectors: uint32(p.Sectors),
			Start: uint32(start), Spacing: uint32(spacing), Spread: uint32(spread),
			Reciprocal: uint32((65536 + p.Sectors - 1) / p.Sectors)}
	}
}

// The polling store must visibly change the word before the first read.
// Keep the adjacent, untouched words distinct from the stored value.
func (p Parameters) initialWord() uint32 {
	if p.Family == Polling && p.Init == "store" {
		return seed + 1
	}
	return seed
}

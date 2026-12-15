package loopkernels

import (
	"fmt"
	"maps"
	"slices"
)

// InstructionSequenceObject contains both dependency modes of every pair and gap.
const InstructionSequenceObject = "sequence.hsaco"

var sequenceGaps = []int{0, 1, 2, 3, 4, 8, 16, 64}

// The checksum is accumulated in a VGPR modulo 2^32. VMEM reads the low
// word of each thread's all-ones sentinel. LDS reads an initialized seven.
// Both branch consumers test full masks and must never skip an increment.
var sequenceIncrements = map[string]int{
	"valu_valu": 7, "valu_salu": 1, "valu_branch": 1, "salu_valu": 1,
	"salu_branch": 1, "valu_vmem": -1, "valu_lds": 7, "firstlane": 4,
}

// InstructionSequencePairs lists the supported producer/consumer pairs in sorted order.
func InstructionSequencePairs() []string {
	return slices.Sorted(maps.Keys(sequenceIncrements))
}

// InstructionSequenceGaps lists the supported counts of independent filler instructions.
func InstructionSequenceGaps() []int {
	return slices.Clone(sequenceGaps)
}

// InstructionSequenceKernel selects one matched producer/consumer kernel.
func InstructionSequenceKernel(pair, dependency string, gap, iterations, blocks, threads int) (Kernel, error) {
	if err := CheckLaunch(iterations, blocks, threads); err != nil {
		return Kernel{}, err
	}
	if blocks != 1 || (threads != 64 && threads != 256 && threads != 1024) {
		return Kernel{}, fmt.Errorf("instruction_sequence requires one workgroup of 1, 4 or 16 full waves")
	}
	inc, ok := sequenceIncrements[pair]
	if !ok {
		return Kernel{}, fmt.Errorf("unsupported instruction pair %q, choose from %v", pair, InstructionSequencePairs())
	}
	if dependency != "dependent" && dependency != "independent" {
		return Kernel{}, fmt.Errorf("unsupported dependency %q, choose dependent or independent", dependency)
	}
	if !slices.Contains(sequenceGaps, gap) {
		return Kernel{}, fmt.Errorf("unsupported instruction gap %d, choose from %v", gap, sequenceGaps)
	}
	return Kernel{
		Name:     fmt.Sprintf("seq_%s_%s_g%d", pair, dependency, gap),
		Object:   InstructionSequenceObject,
		Expected: uint64(uint32(iterations) * uint32(inc)),
	}, nil
}

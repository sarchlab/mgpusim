package runner

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/sarchlab/mgpusim/v5/nvidia/benchmark"
	"github.com/sarchlab/mgpusim/v5/nvidia/smsp"
)

// OpcodeCount is the number of dynamic warp instructions of one opcode, and
// how the simulator resolves that opcode to a pipeline template.
type OpcodeCount struct {
	Opcode   string `json:"opcode"`
	Count    uint64 `json:"count"`
	Match    string `json:"match"`    // exact, family, similar or default
	Template string `json:"template"` // the PipelineTable entry used
}

// OpcodeMix is the dynamic instruction mix of a benchmark's kernels.
type OpcodeMix struct {
	Total   uint64        `json:"total"`
	Opcodes []OpcodeCount `json:"opcodes"` // most frequent first
}

// CountOpcodes counts the dynamic warp instructions of every kernel in bm.
func CountOpcodes(bm *benchmark.Benchmark) OpcodeMix {
	counts := map[string]uint64{}

	var total uint64

	for _, exec := range bm.TraceExecs {
		k, ok := exec.(*benchmark.ExecKernel)
		if !ok {
			continue
		}

		for _, tb := range k.Kernel.Threadblocks {
			for _, w := range tb.Warps {
				for _, inst := range w.Instructions {
					counts[inst.OpCode.String()]++
					total++
				}
			}
		}
	}

	mix := OpcodeMix{Total: total, Opcodes: make([]OpcodeCount, 0, len(counts))}
	for op, n := range counts {
		match, tpl := smsp.PipelineMatch(op)
		mix.Opcodes = append(mix.Opcodes, OpcodeCount{Opcode: op, Count: n, Match: match, Template: tpl})
	}

	sort.Slice(mix.Opcodes, func(i, j int) bool {
		a, b := mix.Opcodes[i], mix.Opcodes[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}

		return a.Opcode < b.Opcode
	})

	return mix
}

// writeOpcodeMix writes the instruction mix of bm as JSON to path.
func writeOpcodeMix(bm *benchmark.Benchmark, path string) error {
	data, err := json.MarshalIndent(CountOpcodes(bm), "", "  ")
	if err != nil {
		return err
	}

	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write opcode mix: %w", err)
	}

	return nil
}

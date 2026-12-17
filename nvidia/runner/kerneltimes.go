package runner

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/sarchlab/akita/v5/sim/timing"

	"github.com/sarchlab/mgpusim/v5/nvidia/benchmark"
	"github.com/sarchlab/mgpusim/v5/nvidia/driver"
)

// KernelTime is the simulated lifetime of one kernel launch, in core clock
// cycles from the start of the simulation. Cycles is EndCycle - StartCycle:
// it excludes the driver's launch overhead before the kernel.
type KernelTime struct {
	Index      int    `json:"index"` // launch order in kernelslist.g, from 0
	Name       string `json:"name"`  // the .traceg "-kernel name", often mangled
	StartCycle uint64 `json:"start_cycle"`
	EndCycle   uint64 `json:"end_cycle"`
	Cycles     uint64 `json:"cycles"`
}

// KernelTimes pairs the driver's launches (dispatch order) with the kernels of
// bm (kernelslist.g order); the driver dispatches in the order they were run.
func KernelTimes(bm *benchmark.Benchmark, launches []driver.Launch, freq timing.Freq) []KernelTime {
	var names []string

	for _, exec := range bm.TraceExecs {
		if k, ok := exec.(*benchmark.ExecKernel); ok {
			names = append(names, k.Kernel.FileHeader.KernelName)
		}
	}

	out := make([]KernelTime, 0, len(launches))

	for i, l := range launches {
		kt := KernelTime{Index: i, StartCycle: freq.Cycle(l.Start), EndCycle: freq.Cycle(l.End)}
		if i < len(names) {
			kt.Name = names[i]
		}

		if kt.EndCycle > kt.StartCycle {
			kt.Cycles = kt.EndCycle - kt.StartCycle
		}

		out = append(out, kt)
	}

	return out
}

func writeKernelTimes(times []KernelTime, path string) error {
	data, err := json.MarshalIndent(times, "", "  ")
	if err != nil {
		return fmt.Errorf("encode kernel times: %w", err)
	}

	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write kernel times: %w", err)
	}

	return nil
}

//go:build calibration

package sample

import (
	"flag"
	"fmt"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/calibration"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

var waveClock = flag.String("wave-clock", "",
	"Replay a wave-clock-v1 manifest with -timing -verify. See docs/amd-wave-clock.md.")

var reportWaveClock = flag.Bool("report-wave-clock", false,
	"With -wave-clock, stream raw per-wave clock readings to SQLite.")

func reportPlacementLaunchID() bool { return *reportWaveClock }

func (c Config) installHooks(s *sim.Simulation, r *runtime.Runtime) (func() error, error) {
	if *waveClock == "" {
		if *reportWaveClock {
			return nil, fmt.Errorf("-report-wave-clock requires -wave-clock")
		}
		return func() error { return nil }, nil
	}
	if !c.Timing || !c.Verify || len(c.GPUIDs) != 1 || *unifiedGPUFlag != "" ||
		(c.GPUType != gpuTypeMI300X && c.GPUType != gpuTypeMI355X) {
		return nil, fmt.Errorf("-wave-clock requires -timing -verify on one MI300X or MI355X")
	}
	arch := "gfx942"
	if c.GPUType == gpuTypeMI355X {
		arch = "gfx950"
	}
	return calibration.InstallWaveClockWithTrace(s, r, *waveClock, arch, *reportWaveClock)
}

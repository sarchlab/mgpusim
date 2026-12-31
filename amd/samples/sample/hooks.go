//go:build !calibration

package sample

import (
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func (c Config) installHooks(*sim.Simulation, *runtime.Runtime) (func() error, error) {
	return func() error { return nil }, nil
}

func reportPlacementLaunchID() bool { return false }

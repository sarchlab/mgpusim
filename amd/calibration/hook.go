// Package calibration replays archived hardware measurements using AMD
// runtime hooks. Only the host-side calibration build imports this package.
package calibration

import (
	"fmt"
	"io"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// InstallWaveClock validates a manifest, attaches the hook and returns a
// function that publishes all verified launch spans to the simulation's
// recorder. Call it once after the host run succeeds and before Terminate.
func InstallWaveClock(s *sim.Simulation, rt *runtime.Runtime, path, arch string) (func() error, error) {
	if rt.LaunchCount() != 0 {
		return nil, fmt.Errorf("wave clock must be installed before the first launch")
	}
	for _, existing := range rt.Hooks() {
		if _, ok := existing.(*waveReplay); ok {
			return nil, fmt.Errorf("wave clock already installed")
		}
	}
	replay := new(waveReplay)
	if err := replay.load(path, arch); err != nil {
		return nil, err
	}
	if s == nil || s.DataRecorder() == nil {
		return nil, fmt.Errorf("wave clock requires a simulation with recording enabled")
	}
	s.RegisterResource(replay)
	rt.AcceptHook(replay)
	return func() error { return replay.record(rt, s.DataRecorder()) }, nil
}

func (r *waveReplay) Func(h hooking.HookCtx) {
	rt := h.Domain.(*runtime.Runtime)
	switch h.Pos {
	case runtime.HookPosBeforeKernelLaunch:
		r.prepare(rt, h.Item.(*runtime.KernelLaunch))
	case runtime.HookPosKernelCompleted:
		r.complete(rt, h.Item.(runtime.KernelCompletion))
	}
}

// Only value state is retained across host steps. Akita checkpoints the
// hook alongside the runtime, including in-flight address ranges.
func (r *waveReplay) Name() string { return "AMDWaveClock" }

func (r *waveReplay) SaveCheckpoint(w io.Writer) error {
	return modeling.WriteCheckpoint(w, *r, nil)
}

func (r *waveReplay) LoadCheckpoint(reader io.Reader) error {
	var restored waveReplay
	if err := modeling.ReadCheckpoint(reader, &restored, nil); err != nil {
		return err
	}
	*r = restored
	return nil
}

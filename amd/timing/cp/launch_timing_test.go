package cp

import (
	"testing"

	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// A prefetched request is warm at admission and can cool before handoff.
func TestIdleSampling(t *testing.T) {
	for _, tc := range []struct {
		name             string
		atDispatch       bool
		gap              timing.VTimeInPicoSec
		copyKernel, busy bool
		want             int
	}{
		{"arrival", false, 2000, false, false, 0},
		{"warm", true, 1000, false, false, 0},
		{"idle", true, 2000, false, false, 7},
		{"long idle", true, 3000, false, false, 11},
		{"driver copy", true, 3000, true, false, 0},
		{"in flight", true, 3000, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := checkpointCP(t, "round-robin", func(spec *Spec) {
				spec.IdleAtDispatch = tc.atDispatch
				spec.IdleHoldRatio = 2
				spec.IdleExitCycles = 7
				spec.LongIdleAfter = 3000
				spec.LongIdleExitCycles = 11
			})
			c.State.KernelsDone = 1
			c.State.LastKernelWaves = 1000
			launch := protocol.LaunchKernelReq{InternalCopy: tc.copyKernel}
			m := c.Middlewares.Data
			if ready, _ := m.admit(messaging.Msg{ID: c.NewID(), Payload: launch}); !ready {
				t.Fatal("unexpected admission stall")
			}
			c.TickAt(tc.gap)
			if err := s.Engine().(*timing.SerialEngine).RunUntil(tc.gap); err != nil {
				t.Fatal(err)
			}
			c.State.Dispatchers[1].IsDispatching = tc.busy
			m.scheduleLaunch(0, launch)
			if got := c.State.Dispatchers[0].LaunchDelay; got != tc.want {
				t.Fatalf("launch delay %d, want %d", got, tc.want)
			}
		})
	}
}

func TestDispatchScopeCost(t *testing.T) {
	_, c := checkpointCP(t, "round-robin", func(spec *Spec) {
		spec.SystemFenceCycles = 19
		spec.IdleExitCycles = 7
		spec.IdleAtDispatch = true
	})
	m := c.Middlewares.Data
	releases := []kernels.FenceScope{kernels.FenceScopeNone, kernels.FenceScopeAgent, kernels.FenceScopeSystem}
	for _, release := range releases {
		for _, acquire := range []kernels.FenceScope{kernels.FenceScopeAgent, kernels.FenceScopeSystem} {
			c.State.Dispatchers[0].LaunchDelay = 0
			var launch protocol.LaunchKernelReq
			launch.Packet.Header = kernels.OrderedDispatchHeader(acquire, release)
			c.State.KernelsDone = 1
			m.scheduleLaunch(0, launch)
			want := 7
			if acquire == kernels.FenceScopeSystem {
				want += 19
			}
			if got := c.State.Dispatchers[0].LaunchDelay; got != want {
				t.Fatalf("acquire %d release %d delay %d, want %d", acquire, release, got, want)
			}
		}
	}
}

func TestDriverCopyRetainsOrdinaryExit(t *testing.T) {
	s, c := checkpointCP(t, "round-robin", func(spec *Spec) {
		spec.IdleAtDispatch = true
		spec.IdleExitCycles = 7
		spec.LongIdleAfter = 3000
		spec.LongIdleExitCycles = 11
		spec.SystemFenceCycles = 19
	})
	c.State.KernelsDone = 1
	c.TickAt(3000)
	if err := s.Engine().(*timing.SerialEngine).RunUntil(3000); err != nil {
		t.Fatal(err)
	}
	launch := protocol.LaunchKernelReq{InternalCopy: true}
	launch.Packet.Header = kernels.OrderedDispatchHeader(kernels.FenceScopeSystem, kernels.FenceScopeSystem)
	m := c.Middlewares.Data
	if ready, _ := m.admit(messaging.Msg{ID: c.NewID(), Payload: launch}); !ready {
		t.Fatal("unexpected admission stall")
	}
	m.scheduleLaunch(0, launch)
	if got := c.State.Dispatchers[0].LaunchDelay; got != 7 {
		t.Fatalf("driver copy delay %d, want 7", got)
	}
}

func TestInvalidLaunchTiming(t *testing.T) {
	for name, s := range map[string]Spec{
		"negative scope":     {SystemFenceCycles: -1},
		"negative long idle": {LongIdleExitCycles: -1},
		"no threshold":       {IdleExitCycles: 1, LongIdleExitCycles: 2},
		"no ordinary idle":   {LongIdleAfter: 2, LongIdleExitCycles: 1},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("invalid timing accepted")
				}
			}()
			s.validateKernelTiming()
		})
	}
}

package cu

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// barrierScenario places the waves of one work-group in the scheduler, each
// running the special instruction named for it: 'B' for s_barrier, 'E' for
// s_endpgm.
func barrierScenario(t *testing.T, kinds string) (*ComputeUnit, *SchedulerImpl, []*Wavefront) {
	t.Helper()
	c := checkpointCU(t)
	waves := lifecycleGroup(c, len(kinds)).waves()
	scheduler := c.Scheduler.(*SchedulerImpl)
	scheduler.state().Internal = nil
	for i, w := range waves {
		c.WfPools[0].AddWf(w)
		encoding := []byte{0, 0, 0x8a, 0xbf} // s_barrier
		if kinds[i] == 'E' {
			encoding = []byte{0, 0, 0x81, 0xbf} // s_endpgm
		}
		w.setTestInst(lifecycleInstruction(t, c, encoding))
		w.execution().State = wavefront.WfRunning
		c.beginInstruction(w, w.InstID())
		scheduler.state().Internal = append(scheduler.state().Internal, w.handle)
	}

	return c, scheduler, waves
}

// assertBarrierOpened checks that the barrier is open: the scheduler holds no
// wave, the waves that ran s_barrier are ready, the ones that ran s_endpgm
// have ended, and every instruction completed exactly once.
func assertBarrierOpened(t *testing.T, scheduler *SchedulerImpl, waves []*Wavefront, kinds string) {
	t.Helper()
	if n := len(scheduler.state().Internal); n != 0 {
		t.Fatalf("%d waves are still in the scheduler", n)
	}
	if n := len(scheduler.state().Barrier); n != 0 {
		t.Fatalf("%d waves are still in the barrier buffer", n)
	}
	for i, w := range waves {
		state := w.execution().State
		if kinds[i] == 'E' && !executionEnded(state) {
			t.Fatalf("wave %d ran s_endpgm and is in state %v", i, state)
		}
		if kinds[i] == 'B' && state != wavefront.WfReady {
			t.Fatalf("wave %d is in state %v after the barrier, want ready", i, state)
		}
		if n := w.execution().InFlightInsts; n != 0 {
			t.Fatalf("wave %d has %d instructions in flight: its instruction did not complete exactly once", i, n)
		}
	}
}

// A barrier opens when the last wave of the work-group reaches it, and every
// s_barrier completes once.
func TestBarrierOpensWhenAllWavesArrive(t *testing.T) {
	const kinds = "BBB"
	_, scheduler, waves := barrierScenario(t, kinds)
	scheduler.EvaluateInternalInst()
	assertBarrierOpened(t, scheduler, waves, kinds)
}

// The waves at a barrier do not wait for a wave that has run s_endpgm,
// whichever is evaluated first: a wave that reaches the barrier after the
// other one ended opens it.
func TestBarrierDoesNotWaitForEndedWave(t *testing.T) {
	for _, kinds := range []string{"BEB", "EBB", "BBE"} {
		t.Run(kinds, func(t *testing.T) {
			_, scheduler, waves := barrierScenario(t, kinds)
			scheduler.EvaluateInternalInst()
			assertBarrierOpened(t, scheduler, waves, kinds)
		})
	}
}

// A wave that finds the barrier buffer full keeps its s_barrier in the
// scheduler. When the barrier opens it leaves the scheduler with the others,
// its s_barrier completed once, and is not evaluated again.
func TestBarrierReleasesWavesHeldOutsideAFullBuffer(t *testing.T) {
	const kinds = "BBBB"
	_, scheduler, waves := barrierScenario(t, kinds)
	scheduler.barrierBufferSize = 1
	scheduler.EvaluateInternalInst()
	assertBarrierOpened(t, scheduler, waves, kinds)

	// The same when the waves arrive in different cycles.
	_, scheduler, waves = barrierScenario(t, kinds)
	scheduler.barrierBufferSize = 1
	all := scheduler.state().Internal
	scheduler.state().Internal = all[:3]
	scheduler.EvaluateInternalInst()
	if len(scheduler.state().Barrier) != 1 || len(scheduler.state().Internal) != 2 {
		t.Fatalf("%d waves buffered and %d held in the scheduler, want 1 and 2",
			len(scheduler.state().Barrier), len(scheduler.state().Internal))
	}
	scheduler.state().Internal = append(scheduler.state().Internal, waves[3].handle)
	scheduler.EvaluateInternalInst()
	assertBarrierOpened(t, scheduler, waves, kinds)
}

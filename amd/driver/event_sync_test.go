package driver

import (
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func timedStream(t *testing.T, delay timing.VTimeInPicoSec) aqlStream {
	t.Helper()
	return aqlStream{newRuntimeConfiguredFixture(t, false, func(s *Spec) {
		s.EventSyncDelay = delay
	}, func(s *rt.RuntimeSpec) {
		s.AQLSlots = 2
		s.CacheLineBytes = 128
	}), t}
}

func (f aqlStream) enqueueTimedKernel() {
	code := &insts.KernelCodeObject{Data: []byte{0, 0, 0x81, 0xbf},
		KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{}}
	f.r.EnqueueEventTimedKernel(f.q, code, [3]uint32{64, 1, 1}, [3]uint16{64, 1, 1}, nil)
}

func TestStopEventWaitIsQueueLocal(t *testing.T) {
	const delay = 100_000
	f := timedStream(t, delay)
	f.enqueueTimedKernel()
	f.enqueueKernel(false)
	f.upload(4)
	f.upload(64)
	first := f.dispatch(1)
	f.blocked()
	f.reply(first, protocol.LaunchKernelRsp{})
	f.blocked()

	other := f.r.EnqueueRecordEvent(f.r.CreateCommandQueue(f.ctx))
	tickDriver(f.c)
	if at, err := f.r.EventTime(other); err != nil || at != 0 {
		t.Fatalf("unrelated queue waited for host: %d, %v", at, err)
	}
	engine := f.s.Engine().(*timing.SerialEngine)
	if err := engine.RunUntil(delay - 1); err != nil {
		t.Fatal(err)
	}
	f.blocked()
	if err := engine.RunUntil(delay); err != nil {
		t.Fatal(err)
	}
	f.upload(64)
	f.reply(f.dispatch(2), protocol.LaunchKernelRsp{})
}

func TestStopEventWaitCheckpoint(t *testing.T) {
	const delay = 100_000
	f := timedStream(t, delay)
	f.enqueueTimedKernel()
	marker := f.r.EnqueueRecordEvent(f.q)
	f.upload(4)
	f.upload(64)
	f.reply(f.dispatch(1), protocol.LaunchKernelRsp{})
	path := filepath.Join(t.TempDir(), "wait")
	if err := f.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	for _, restore := range []bool{false, true} {
		if restore {
			if err := f.s.LoadCheckpoint(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.s.Run(); err != nil {
			t.Fatal(err)
		}
		if at, err := f.r.EventTime(marker); err != nil || at != delay {
			t.Fatalf("restored=%t marker at %d, want %d: %v", restore, at, delay, err)
		}
	}
}

func TestFinalStopEventNeedsNoWakeup(t *testing.T) {
	const delay = 100_000
	f := timedStream(t, delay)
	f.enqueueTimedKernel()
	f.upload(4)
	f.upload(64)
	f.reply(f.dispatch(1), protocol.LaunchKernelRsp{})
	if err := f.s.Run(); err != nil {
		t.Fatal(err)
	}
	if f.c.CurrentTime() >= delay {
		t.Fatal("unused host wait kept the simulation alive")
	}
	marker := f.r.EnqueueRecordEvent(f.q)
	f.c.TickLater()
	if err := f.s.Run(); err != nil {
		t.Fatal(err)
	}
	if at, err := f.r.EventTime(marker); err != nil || at != delay {
		t.Fatalf("next phase marker at %d, want %d: %v", at, delay, err)
	}
}

func TestDisabledStopEventKeepsUploadOverlap(t *testing.T) {
	f := timedStream(t, 0)
	f.enqueueTimedKernel()
	f.enqueueKernel(false)
	f.upload(4)
	f.upload(64)
	first := f.dispatch(1)
	f.upload(64)
	second := f.dispatch(2)
	f.reply(first, protocol.LaunchKernelRsp{})
	f.reply(second, protocol.LaunchKernelRsp{})
	if len(f.c.State.EventWaits) != 0 || f.r.Unfinished()[0] != 0 {
		t.Fatal("unexpected host wait")
	}
}

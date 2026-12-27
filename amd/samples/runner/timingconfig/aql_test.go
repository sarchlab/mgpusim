package timingconfig

import (
	"bytes"
	"os"
	"testing"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

type launchLog struct {
	tasks.NopObserver
	launches map[uint64][]tasks.Task
}

func (l *launchLog) TaskEnded(task tasks.Task) {
	if task.Kind != tasks.KindReqIn || task.What != "LaunchKernelReq" {
		return
	}
	req := task.Detail.(messaging.Msg).Payload.(protocol.LaunchKernelReq)
	l.launches[req.QueueID] = append(l.launches[req.QueueID], task)
}

// Interleave two queues, wrap each ring, and stop at an event before
// publishing the last launch. Inspect the actual CP handling interval.
func TestAQLStreams(t *testing.T) {
	for _, tc := range []struct {
		name  string
		slots int
		host  bool
	}{
		{"device", 3, false}, {"host", 3, true}, {"direct", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := buildMigrationPlatformWithSimulation(t, "mi300x", func(b Builder) Builder {
				return b.WithNumGPUs(1).WithAQLQueue(tc.slots, min(2, tc.slots), tc.host)
			}, sim.MakeBuilder().WithTaskTracking())
			runAQLStreams(t, p, tc.slots, tc.host)
		})
	}
}

func runAQLStreams(t *testing.T, p migrationPlatform, slots int, host bool) {
	t.Helper()
	r := p.driver.Resources.Runtime
	c := p.cps["GPU[1].CommandProcessor"]
	log := &launchLog{launches: make(map[uint64][]tasks.Task)}
	p.sim.TaskTracker().Subscribe(log, c)
	reads := 0
	if slots > 0 {
		c.Ports.ToQueue[0].AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
			if h.Pos != messaging.HookPosPortMsgSend {
				return
			}
			read := h.Item.(messaging.Msg).Payload.(memprotocol.ReadReq)
			if r.IsHostPAddr(read.Address) != host || read.AccessByteSize != 64 {
				t.Fatalf("bad read %+v", read)
			}
			reads++
		}})
	}
	image, err := os.ReadFile("../../../benchmarks/microbench/emptykernel/kernels_gfx942.hsaco")
	if err != nil {
		t.Fatal(err)
	}
	code := insts.LoadKernelCodeObjectFromBytes(image, "empty_kernel")
	ctx := r.Init()
	events := make(map[rt.CommandQueue]rt.Event)
	scopes := make(map[rt.CommandQueue]kernels.FenceScope)
	for _, scope := range []kernels.FenceScope{kernels.FenceScopeAgent, kernels.FenceScopeSystem} {
		q := r.CreateCommandQueue(ctx)
		scopes[q] = scope
		// The second stream also exposes the slot through the dispatch
		// SGPRs. Its next device upload must handle cache maintenance.
		code.EnableSgprDispatchPtr = scope == kernels.FenceScopeSystem
		code.WFSgprCount = max(16, code.WFSgprCount)
		for i := 1; i <= 6; i++ {
			if i == 6 {
				events[q] = r.EnqueueRecordEvent(q)
			}
			r.EnqueueLaunchKernelWithFenceScopes(q, code,
				[3]uint32{uint32(i * 64), 1, 1}, [3]uint16{64, 1, 1}, nil, scope, scope)
		}
	}
	p.driver.TickLater()
	if err := p.sim.Run(); err != nil {
		t.Fatal(err)
	}
	if slots > 0 && reads != 12 {
		t.Fatalf("read %d packets, want 12", reads)
	}
	for q, ev := range events {
		at, err := r.EventTime(ev)
		if err != nil || r.Unfinished()[q-1] != 0 {
			t.Fatalf("queue %d unfinished: %v %v", q, r.Unfinished(), err)
		}
		checkAQLStream(t, log.launches[uint64(q)], at, slots, scopes[q])
	}
}

func checkAQLStream(t *testing.T, launches []tasks.Task, at timing.VTimeInPicoSec, slots int, want kernels.FenceScope) {
	t.Helper()
	if len(launches) != 6 {
		t.Fatalf("got %d kernel dispatches", len(launches))
	}
	var base uint64
	for i, l := range launches {
		req := l.Detail.(messaging.Msg).Payload.(protocol.LaunchKernelReq)
		if l.EndTime <= l.StartTime || i > 0 && l.StartTime < launches[i-1].EndTime {
			t.Fatal("incorrect dispatch interval")
		}
		if req.Packet.GridSizeX != uint32((i+1)*64) {
			t.Fatalf("wrong launch %d packet %+v", i, req.Packet)
		}
		scope, ok := req.Packet.ReleaseFence()
		if !ok || scope != want {
			t.Fatal("missing fence scope")
		}
		if slots == 0 {
			continue
		}
		if i == 0 {
			base = req.PacketAddress
		}
		if req.Packet.CompletionSignal != uint64(i+1) || req.PacketAddress != base+uint64(i%slots*64) {
			t.Fatalf("wrong ring slot %+v", req)
		}
	}
	if at < launches[4].EndTime || at > launches[5].StartTime {
		t.Fatal("event crossed dispatch")
	}
}

// Launch a real store kernel as application work. The packet itself asks
// for no release. Only the second submission requests a trailing fence.
func TestTrailingReleasePublishesStoresToCompletionHook(t *testing.T) {
	p := buildMigrationPlatform(t, "mi300x", func(b Builder) Builder {
		return b.WithNumGPUs(1).WithAQLQueue(3, 2, true)
	})
	image, err := os.ReadFile("../../../runtime/kernels/host_copy.hsaco")
	if err != nil {
		t.Fatal(err)
	}
	code := insts.LoadKernelCodeObjectFromBytes(image, "host_copy_1")
	r := p.driver.Resources.Runtime
	ctx := r.Init()
	q := r.CreateCommandQueue(ctx)
	const n = 512
	src := r.AllocateHostBuffer(q, 2*n)
	first, second := bytes.Repeat([]byte{0x6b}, n), bytes.Repeat([]byte{0xc4}, n)
	if err := r.WriteHost(src, append(first, second...)); err != nil {
		t.Fatal(err)
	}
	dst := r.AllocateZeroedBuffer(q, n, false)
	var seen [][]byte
	r.AcceptHook(&fenceProbe{func(h hooking.HookCtx) {
		switch h.Pos {
		case rt.HookPosBeforeKernelLaunch:
			launch := h.Item.(*rt.KernelLaunch)
			launch.TrailingRelease = launch.LaunchID == 2
		case rt.HookPosKernelCompleted:
			var got []byte
			r.InspectMemory(ctx, dst, n, func(_ uint64, page []byte) { got = append(got, page...) })
			seen = append(seen, got)
		}
	}})
	for i := range 2 {
		r.EnqueueLaunchKernelWithReleaseFence(q, code, [3]uint32{n, 1, 1}, [3]uint16{n, 1, 1},
			&[2]rt.Ptr{src.Address + rt.Ptr(i*n), dst}, kernels.FenceScopeNone)
	}
	p.driver.TickLater()
	if err := p.sim.Run(); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || !bytes.Equal(seen[0], make([]byte, n)) || !bytes.Equal(seen[1], second) {
		t.Fatal("expected private writes at the first completion and published bytes at the second")
	}
}

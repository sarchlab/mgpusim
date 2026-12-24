package hws

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/resource"
)

type testLink struct{ hooking.HookableBase }

func (*testLink) Name() string                   { return "test" }
func (l *testLink) BindPort(p messaging.Port)    { p.BindConnection(l) }
func (*testLink) Unplug(messaging.Port)          {}
func (*testLink) NotifyAvailable(messaging.Port) {}
func (*testLink) NotifySend(messaging.Port)      {}

func rig(t *testing.T) (*sim.Simulation, *Comp) {
	t.Helper()
	spec := DefaultSpec()
	spec.NumACEs = 2
	spec.MinWGCycles = 8
	spec.NumDies = 2
	spec.Die = 1
	spec.CUs = []resource.CUConfig{{Port: "CU.Top", WavefrontPools: []int{1},
		VectorCounts: []int{256}, ScalarCount: 256, LDSCapacity: 1024}}
	return rigWithSpec(t, spec)
}

func rigWithSpec(t *testing.T, spec Spec) (*sim.Simulation, *Comp) {
	t.Helper()
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	c := modeling.MakeBuilder[*Comp](spec).WithSimulation(s).Build("HWS")
	for _, name := range []string{"ToCP", "ToCUs"} {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 8, OutgoingCapacity: 1}).Build()
		c.BindPort(name, p)
		(&testLink{}).BindPort(p)
	}
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestSharedIssueAndCheckpoint(t *testing.T) {
	s, c := rig(t)
	grid := kernels.NewGridBuilder(c)
	grid.SetKernel(kernels.KernelLaunchInfo{
		CodeObject: &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			WFSgprCount: 16, WIVgprCount: 4, GroupSegmentByteSize: 256}},
		Packet: &kernels.HsaKernelDispatchPacket{GridSizeX: 640, GridSizeY: 1, GridSizeZ: 1,
			WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1},
		Selection: kernels.WGSelection{Partitioned: true, First: 2, End: 7}})
	for q := uint64(1); q <= 2; q++ {
		c.Ports.ToCP.Deliver(messaging.Msg{ID: c.NewID(), Src: "CP.ToHWS", Dst: c.Ports.ToCP.AsRemote(),
			Payload: protocol.XCDLaunch{QueueID: q, Grid: grid.Snapshot()}})
	}
	if err := s.Engine().(*timing.SerialEngine).RunUntil(5000); err != nil {
		t.Fatal(err)
	}
	if len(c.State.Pending) != 1 || c.State.ACEs[1].Slots[0].Request == 0 {
		t.Fatal("expected concurrent ACE residency with a single issued workgroup")
	}
	path := filepath.Join(t.TempDir(), "active")
	if err := s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	want := finish(t, s, c)
	replay, other := rig(t)
	if err := replay.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	if got := finish(t, replay, other); !reflect.DeepEqual(got, want) {
		t.Fatalf("replay %v, want %v", got, want)
	}
}

func finish(t *testing.T, s *sim.Simulation, c *Comp) []int {
	t.Helper()
	var issues, groups, aces []int
	done := 0
	for i := 5; i < 80; i++ {
		if req, ok := c.Ports.ToCUs.RetrieveOutgoing(); ok {
			issues = append(issues, i)
			groups = append(groups, req.Payload.(protocol.MapWGReq).WorkGroup.IDX)
			aces = append(aces, c.State.Pending[req.ID].ACE)
			c.Ports.ToCUs.Deliver(messaging.Msg{ID: c.NewID(), Src: req.Dst, Dst: req.Src,
				Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{req.ID}}})
		}
		if _, ok := c.Ports.ToCP.RetrieveOutgoing(); ok {
			done++
		}
		if err := s.Engine().(*timing.SerialEngine).RunUntil(timing.VTimeInPicoSec(i+1) * 1000); err != nil {
			t.Fatal(err)
		}
	}
	if done != 2 || len(c.State.Pending) != 0 || len(c.State.CUs[0].Reserved) != 0 ||
		!reflect.DeepEqual(groups, []int{3, 3, 5, 5}) || !reflect.DeepEqual(aces, []int{0, 1, 0, 1}) {
		t.Fatalf("done %d groups %v ACEs %v", done, groups, aces)
	}
	if issues[2]-issues[1] != 8 || issues[3]-issues[2] != 8 {
		t.Fatalf("shared issue cycles %v", issues)
	}
	return issues
}

func TestRotationCheckpointAndQueueSlots(t *testing.T) {
	spec := DefaultSpec()
	spec.QueuesPerACE = 2
	spec.CUsPerSE = []int{1, 2, 1, 2}
	for i := range 6 {
		spec.CUs = append(spec.CUs, resource.CUConfig{
			Port: messaging.RemotePort(fmt.Sprintf("CU%d.Top", i)), WavefrontPools: []int{1},
			VectorCounts: []int{256}, ScalarCount: 256, LDSCapacity: 1024,
		})
	}
	s, c := rigWithSpec(t, spec)
	launch(c, 1, 7)
	checkIssues(t, s, c, 0, 1, 3)

	path := filepath.Join(t.TempDir(), "rotating")
	if err := s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	replay, other := rigWithSpec(t, spec)
	if err := replay.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	// The two single-CU engines are exhausted. After the sweep, the
	// seventh group starts a second sweep from the current engine.
	checkIssues(t, replay, other, 4, 2, 5, 0)
	checkDone(t, replay, other)
	// Queue 2 has its own slot. Queue 3 shares queue 1's position.
	launch(other, 2, 1)
	checkIssues(t, replay, other, 0)
	checkDone(t, replay, other)
	launch(other, 3, 4)
	checkIssues(t, replay, other, 1, 3, 4, 0)
	checkDone(t, replay, other)
}

func launch(c *Comp, queue uint64, groups uint32) {
	grid := kernels.NewGridBuilder(c)
	grid.SetKernel(kernels.KernelLaunchInfo{
		CodeObject: &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			WFSgprCount: 16, WIVgprCount: 4, GroupSegmentByteSize: 256}},
		Packet: &kernels.HsaKernelDispatchPacket{GridSizeX: groups * 64, GridSizeY: 1, GridSizeZ: 1,
			WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1}})
	c.Ports.ToCP.Deliver(messaging.Msg{ID: c.NewID(), Src: "CP.ToHWS", Dst: c.Ports.ToCP.AsRemote(),
		Payload: protocol.XCDLaunch{QueueID: queue, Grid: grid.Snapshot()}})
}

func checkIssues(t *testing.T, s *sim.Simulation, c *Comp, want ...int) {
	t.Helper()
	for _, id := range want {
		if err := s.Engine().Run(); err != nil {
			t.Fatal(err)
		}
		req, ok := c.Ports.ToCUs.RetrieveOutgoing()
		if !ok || req.Dst != c.Spec.CUs[id].Port || c.State.Pending[req.ID].Location.CUID != id {
			t.Fatalf("issued to %q, want CU %d", req.Dst, id)
		}
		c.Ports.ToCUs.Deliver(messaging.Msg{ID: c.NewID(), Src: req.Dst, Dst: req.Src,
			Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{req.ID}}})
	}
}

func checkDone(t *testing.T, s *sim.Simulation, c *Comp) {
	t.Helper()
	if err := s.Engine().Run(); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Ports.ToCP.RetrieveOutgoing(); !ok || len(c.State.Pending) != 0 {
		t.Fatal("missing partition completion")
	}
	for i := range c.State.CUs {
		if len(c.State.CUs[i].Reserved) != 0 {
			t.Fatalf("CU %d still has a reservation", i)
		}
	}
}

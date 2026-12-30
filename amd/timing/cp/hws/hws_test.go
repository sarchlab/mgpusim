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
	sendLaunch(c, queue, groups, 0, 0)
}

func sendLaunch(c *Comp, queue uint64, groups uint32, first, ordinal int) {
	sendWithStartup(c, queue, groups, first, ordinal, protocol.XCDAuto, 0, 0)
}

func sendWithStartup(c *Comp, queue uint64, groups uint32, first, ordinal int,
	startup protocol.XCDStartup, header uint16, notBefore timing.VTimeInPicoSec,
) {
	grid := kernels.NewGridBuilder(c)
	grid.SetKernel(kernels.KernelLaunchInfo{
		CodeObject: &insts.KernelCodeObject{KernelCodeObjectMeta: &insts.KernelCodeObjectMeta{
			WFSgprCount: 16, WIVgprCount: 4, GroupSegmentByteSize: 256}},
		Packet: &kernels.HsaKernelDispatchPacket{Header: header, GridSizeX: groups * 64, GridSizeY: 1, GridSizeZ: 1,
			WorkgroupSizeX: 64, WorkgroupSizeY: 1, WorkgroupSizeZ: 1}})
	c.Ports.ToCP.Deliver(messaging.Msg{ID: c.NewID(), Src: "CP.ToHWS", Dst: c.Ports.ToCP.AsRemote(),
		Payload: protocol.XCDLaunch{Startup: startup, NotBefore: notBefore, QueueID: queue, FirstXCD: first,
			LaunchID: ordinal, Grid: grid.Snapshot()}})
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

func TestRotatedPartialStripeAndLaunchID(t *testing.T) {
	spec := DefaultSpec()
	spec.NumDies, spec.Die = 8, 7
	spec.CUsPerSE = []int{1, 2, 1, 2}
	spec.FirstSE, spec.FirstCU = 1, []int{0, 1, 0, 1}
	for i := range 6 {
		spec.CUs = append(spec.CUs, resource.CUConfig{
			Port: messaging.RemotePort(fmt.Sprintf("CU%d.Top", i)), WavefrontPools: []int{1},
			VectorCounts: []int{256}, ScalarCount: 256, LDSCapacity: 1024,
		})
	}
	s, c := rigWithSpec(t, spec)
	// XCD 7 has stripe 1 and therefore gets two groups in a ten-WG grid.
	// XCD 7 in the unrotated grid would receive just group 7.
	for ordinal, targets := range [][]int{{2, 3}, {5, 0}, {1, 3}} {
		sendLaunch(c, 1, 10, 6, ordinal+1)
		for j, want := range targets {
			if err := s.Engine().Run(); err != nil {
				t.Fatal(err)
			}
			req, ok := c.Ports.ToCUs.RetrieveOutgoing()
			if !ok || req.Dst != c.Spec.CUs[want].Port {
				t.Fatalf("ordinal %d: got %s, want CU %d", ordinal+1, req.Dst, want)
			}
			wg := req.Payload.(protocol.MapWGReq)
			if wg.LaunchID != ordinal+1 || wg.WorkGroup.IDX != 1+8*j {
				t.Fatalf("unexpected ordinal %d or grid index %d", wg.LaunchID, wg.WorkGroup.IDX)
			}
			c.Ports.ToCUs.Deliver(messaging.Msg{ID: c.NewID(), Src: req.Dst, Dst: req.Src,
				Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{req.ID}}})
		}
		checkDone(t, s, c)
	}
}

func TestReadinessIsPerSlotAndSurvivesRestore(t *testing.T) {
	spec := DefaultSpec()
	spec.NumACEs, spec.FirstDelayNS, spec.ReuseDelayNS = 2, 70, 8
	spec.CUs = []resource.CUConfig{{Port: "CU.Top", WavefrontPools: []int{1},
		VectorCounts: []int{256}, ScalarCount: 256, LDSCapacity: 1024}}
	s, c := rigWithSpec(t, spec)
	launch(c, 1, 1)
	checkIssues(t, s, c, 0)
	checkDone(t, s, c)
	// A new queue is waiting. An already resident queue may issue first.
	launch(c, 2, 1)
	launch(c, 1, 1)
	until := s.Engine().CurrentTime() + 5000
	if err := s.Engine().(*timing.SerialEngine).RunUntil(until); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "waiting")
	if err := s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	replay, other := rigWithSpec(t, spec)
	if err := replay.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	reused, cold := other.State.ACEs[0].Slots[0], other.State.ACEs[1].Slots[0]
	if reused.Ready <= until || cold.Ready-reused.Ready != 61000 || len(other.State.Pending) != 0 {
		t.Fatalf("expected independent ready times, got %d %d at %d", reused.Ready, cold.Ready, until)
	}
	if err := replay.Engine().(*timing.SerialEngine).RunUntil(reused.Ready + 1000); err != nil {
		t.Fatal(err)
	}
	if other.State.ACEs[0].Slots[0].First != reused.Ready || other.State.ACEs[1].Slots[0].First != 0 {
		t.Fatal("an unready slot interfered with an independent queue")
	}
	first, ok := other.Ports.ToCUs.RetrieveOutgoing()
	if !ok {
		t.Fatal("no issue on reused queue")
	}
	other.Ports.ToCUs.Deliver(messaging.Msg{ID: other.NewID(), Src: first.Dst, Dst: first.Src,
		Payload: protocol.WGCompletionMsg{RspToIDs: []uint64{first.ID}}})
	if err := replay.Engine().Run(); err != nil {
		t.Fatal(err)
	}
	if other.State.ACEs[1].Slots[0].First != cold.Ready {
		t.Fatalf("expected queue 2 to wake at %d", cold.Ready)
	}
}

func TestFirstIssueByStartup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     protocol.XCDStartup
		resident uint64
		delayNS  uint64
	}{
		{"automatic resident", protocol.XCDAuto, 1, 8},
		{"automatic empty", protocol.XCDAuto, 0, 70},
		{"cold overrides resident", protocol.XCDCold, 1, 70},
		{"reuse overrides empty", protocol.XCDReuse, 0, 8},
		{"switch", protocol.XCDSwitch, 1, 110},
		{"wake adds to cold", protocol.XCDWake, 1, 570},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.FirstDelayNS, spec.ReuseDelayNS, spec.SwitchDelayNS, spec.WakeDelayNS = 70, 8, 110, 500
			spec.CUs = []resource.CUConfig{{Port: "CU.Top", WavefrontPools: []int{1},
				VectorCounts: []int{256}, ScalarCount: 256, LDSCapacity: 1024}}
			s, c := rigWithSpec(t, spec)
			c.State.ACEs[0].Slots[0].QueueID = tc.resident
			sendWithStartup(c, 1, 1, 0, 0, tc.mode, 0, 0)
			if err := s.Engine().Run(); err != nil {
				t.Fatal(err)
			}
			// The 1 GHz scheduler accepts the partition at the first tick.
			want := timing.VTimeInPicoSec((1 + tc.delayNS) * 1000)
			if got := c.State.ACEs[0].Slots[0].First; got != want {
				t.Fatalf("first issue at %d ps, want %d ps", got, want)
			}
		})
	}
}

func TestCurrentAcquireSelectsFirstIssue(t *testing.T) {
	const agent, system = kernels.FenceScopeAgent, kernels.FenceScopeSystem
	header := kernels.OrderedDispatchHeader
	for _, tc := range []struct {
		name    string
		header  uint16
		mode    protocol.XCDStartup
		enabled bool
		ns      uint64
	}{
		{"agent with system release", header(agent, system), protocol.XCDReuse, true, 10},
		{"system with agent release", header(system, agent), protocol.XCDReuse, true, 20},
		{"agent switch", header(agent, agent), protocol.XCDSwitch, true, 11},
		{"system cold", header(system, system), protocol.XCDCold, true, 22},
		{"agent wake", header(agent, agent), protocol.XCDWake, true, 512},
		{"no acquire", header(kernels.FenceScopeNone, system), protocol.XCDCold, true, 70},
		{"legacy", 0, protocol.XCDCold, true, 70},
		{"unconfigured", header(agent, agent), protocol.XCDCold, false, 70},
		{"automatic", header(agent, agent), protocol.XCDAuto, true, 70},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.FirstDelayNS, spec.WakeDelayNS = 70, 500
			spec.ScopedStartup = tc.enabled
			spec.AgentNS = StartupProfile{Cold: 12, Reuse: 10, Switch: 11}
			spec.SystemNS = StartupProfile{Cold: 22, Reuse: 20, Switch: 21}
			spec.CUs = []resource.CUConfig{{Port: "CU.Top", WavefrontPools: []int{1},
				VectorCounts: []int{256}, ScalarCount: 256, LDSCapacity: 1024}}
			s, c := rigWithSpec(t, spec)
			sendWithStartup(c, 1, 1, 0, 0, tc.mode, tc.header, 0)
			if err := s.Engine().Run(); err != nil {
				t.Fatal(err)
			}
			want := timing.VTimeInPicoSec((1 + tc.ns) * 1000)
			if got := c.State.ACEs[0].Slots[0].First; got != want {
				t.Fatalf("first issue at %d ps, want %d ps", got, want)
			}
		})
	}
}

func TestExitDeadlineSurvivesCheckpoint(t *testing.T) {
	spec := DefaultSpec()
	spec.FirstDelayNS = 7
	spec.CUs = []resource.CUConfig{{Port: "CU.Top", WavefrontPools: []int{1},
		VectorCounts: []int{256}, ScalarCount: 256, LDSCapacity: 1024}}
	for _, tc := range []struct {
		name           string
		deadline, want timing.VTimeInPicoSec
	}{
		{"already elapsed in transit", 500, 8000},
		{"exit still in progress", 12500, 20000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, c := rigWithSpec(t, spec)
			sendWithStartup(c, 1, 1, 0, 0, protocol.XCDCold, 0, tc.deadline)
			if err := s.Engine().(*timing.SerialEngine).RunUntil(3500); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "during-exit")
			if err := s.SaveCheckpoint(path); err != nil {
				t.Fatal(err)
			}
			replay, other := rigWithSpec(t, spec)
			if err := replay.LoadCheckpoint(path); err != nil {
				t.Fatal(err)
			}
			if err := replay.Engine().Run(); err != nil {
				t.Fatal(err)
			}
			if got := other.State.ACEs[0].Slots[0].First; got != tc.want {
				t.Fatalf("first issue at %d ps, want %d", got, tc.want)
			}
		})
	}
}

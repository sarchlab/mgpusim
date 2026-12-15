package driver

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem/vm"
	fault "github.com/sarchlab/akita/v5/mem/vm/pagefaultprotocol"
	pt "github.com/sarchlab/akita/v5/mem/vm/pagetableprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func newTableFixture(t *testing.T) *fixture {
	t.Helper()
	return newTableFixtureWithGPUs(t, 2, sim.MakeBuilder())
}

func newTableFixtureWithGPUs(t *testing.T, count int, builder sim.Builder) *fixture {
	t.Helper()
	return newFixtureWithSimulation(t, false, func(s *Spec) {
		for gpu := 3; gpu <= count; gpu++ {
			s.GPUs = append(s.GPUs, messaging.RemotePort(fmt.Sprintf("GPU[%d].CommandProcessor", gpu)))
			s.MigrationAgents = append(s.MigrationAgents, messaging.RemotePort(fmt.Sprintf("GPU[%d].PageMigration", gpu)))
		}

		for i := range count + 1 {
			s.PageTables = append(s.PageTables, PageTableTarget{Control: messaging.RemotePort(fmt.Sprintf("MMU%d.Control", i)),
				PoolBase: uint64(i) << 32, PoolNodes: 16})
		}
	}, func(s *runtime.RuntimeSpec) {
		for len(s.Devices) < count {
			s.Devices = append(s.Devices, s.Devices[0])
		}
		s.CPUPageTableBytes, s.GPUPageTableBytes = 65536, 65536
	}, builder)
}

func (f *fixture) answerTables(t *testing.T) {
	t.Helper()
	table := f.c.Middlewares.PageTable
	port := f.c.Ports.PageTable[0]
	for {
		progress := table.Handle(nil)
		for {
			req, ok := port.RetrieveOutgoing()
			if !ok {
				break
			}
			progress = true
			port.Deliver(messaging.Msg{ID: f.s.NewID(), Src: req.Dst, Dst: req.Src,
				RspTo: req.ID, Payload: pt.Rsp{}})
		}
		if !progress {
			return
		}
	}
}

func TestAccessedByFollowsHostJournalOrder(t *testing.T) {
	f := newTableFixture(t)
	pid := f.r.QueuePID(f.q)
	other := f.r.Init()
	otherPID := f.r.QueuePID(f.r.CreateCommandQueue(other))
	addr := f.r.AllocateMemory(f.ctx, 3*testPageSize)
	if f.r.AllocateMemory(other, 3*testPageSize) != addr {
		t.Fatal("expected the same virtual addresses in two PIDs")
	}
	f.r.SetAccessedBy(f.r.InitWithExistingPID(f.ctx), addr+testPageSize-1, 2, 2)
	f.r.Remap(f.ctx, uint64(addr), testPageSize, 1)
	dropped := f.r.AllocateMemory(f.ctx, 1)
	f.r.SetAccessedBy(f.ctx, dropped, 1, 2)
	if err := f.r.FreeMemory(f.ctx, dropped); err != nil {
		t.Fatal(err)
	}
	f.c.Middlewares.PageTable.hostChanges()
	var maps []vm.Page
	for _, op := range f.c.State.PageTables.Streams[2].Queue {
		if op.Request.Command == pt.Map {
			maps = append(maps, op.Request.Mapping)
		}
	}
	first, _ := f.p.Find(pid, uint64(addr))
	second, _ := f.p.Find(pid, uint64(addr)+testPageSize)
	otherView := f.c.State.PageTables.Views[otherPID][uint64(addr)]
	if !slices.Equal(maps, []vm.Page{first, second}) || otherView.Explicit != nil {
		t.Fatalf("unexpected remote publications %+v", maps)
	}
}

// Advice is page granular. On a page that two small allocations share, the
// advice given for one of them covers the other, outlives the advised
// allocation, covers the allocation that takes its slot next, and ends when
// the last allocation in the page is freed and the page is unmapped.
func TestAdviceOnASharedPageLastsUntilThePageIsReleased(t *testing.T) {
	f := newTableFixture(t)
	pid := f.r.QueuePID(f.q)
	table := f.c.Middlewares.PageTable

	a := f.r.AllocateMemory(f.ctx, 1)
	b := f.r.AllocateMemory(f.ctx, 1)
	page, _ := f.p.Find(pid, uint64(a))

	if other, _ := f.p.Find(pid, uint64(b)); other.VAddr != page.VAddr {
		t.Fatalf("the allocations at %#x and %#x do not share a page", a, b)
	}

	explicit := func() []int { return f.c.State.PageTables.Views[pid][page.VAddr].Explicit }

	f.r.SetAccessedBy(f.ctx, a, 1, 2)
	table.hostChanges()

	if !slices.Equal(explicit(), []int{2}) {
		t.Fatalf("after the advice GPU %v has explicit access, want GPU 2", explicit())
	}

	if err := f.r.FreeMemory(f.ctx, a); err != nil {
		t.Fatal(err)
	}

	c := f.r.AllocateMemory(f.ctx, 1)
	table.hostChanges()

	if c != a || !slices.Equal(explicit(), []int{2}) {
		t.Fatalf("after the advised allocation was freed and its slot taken by %#x (want %#x), GPU %v has explicit access",
			c, a, explicit())
	}

	for _, ptr := range []runtime.Ptr{b, c} {
		if err := f.r.FreeMemory(f.ctx, ptr); err != nil {
			t.Fatal(err)
		}
	}

	table.hostChanges()

	if _, advised := f.c.State.PageTables.Views[pid][page.VAddr]; advised {
		t.Fatal("the advice outlived the page")
	}
}

func (f *fixture) requestDecision(t *testing.T, page vm.Page, gpu uint64) fault.Rsp {
	t.Helper()
	port := f.c.Ports.PageFault[0]
	req := messaging.Msg{ID: f.s.NewID(), Src: "IOMMU.PageFault", Dst: port.AsRemote(),
		Payload: fault.Req{PID: page.PID, VAddr: page.VAddr, HasMapping: true, Mapping: page, DeviceID: gpu}}
	port.Deliver(req)
	f.c.Middlewares.Migration.Tick()
	rsp, ok := port.RetrieveOutgoing()
	if !ok || rsp.RspTo != req.ID {
		t.Fatalf("missing decision for %+v", req)
	}
	return rsp.Payload.(fault.Rsp)
}

func TestLazyMapPromotionAndExpiry(t *testing.T) {
	f := newTableFixture(t)
	m := f.c.Middlewares.Migration
	table := f.c.Middlewares.PageTable
	va := f.r.AllocateUnifiedMemory(f.ctx, testPageSize)
	f.answerTables(t)
	page, _ := f.p.Find(f.r.QueuePID(f.q), uint64(va))
	pi := m.pageIndex(page.PID, page.VAddr)
	m.pin(pi, page)
	pinned, _ := f.p.Find(page.PID, page.VAddr)
	table.publish(mappingGroup{PID: page.PID, VAddr: page.VAddr}, pageView{Page: pinned}, 0)
	f.answerTables(t)
	// Leave the lazy Map outstanding. The first walk must retire immediately
	// using the current pinned mapping even when the IOMMU saw the old PTE.
	if got := f.requestDecision(t, page, 2); got.Result != fault.Resolved || got.Mapping != pinned {
		t.Fatalf("decision before any Map ACK: %+v", got)
	}
	stream := &f.c.State.PageTables.Streams[2]
	f.enqueue(f.q, runtime.Command{Kind: runtime.LaunchKernel})
	if !table.ready(f.q) {
		t.Fatal("opportunistic fill blocked an unrelated kernel launch")
	}
	queueLen := len(stream.Queue)
	if queueLen == 0 || stream.Queue[queueLen-1].Request.Command != pt.Map {
		t.Fatalf("missing lazy Map: %+v", stream.Queue)
	}
	f.r.SetAccessedBy(f.ctx, va, 1, 2)
	table.hostChanges()
	if table.ready(f.q) || len(stream.Queue) != queueLen || f.c.State.PageTables.PendingPages[page.PID][page.VAddr] != 1 {
		t.Fatal("advice failed to join the pending Map")
	}
	m.state().Pages[pi].Service = serviceUnpin
	m.held(pi)
	if stream.Queue[queueLen].Request.Command != pt.Remap ||
		stream.Queue[queueLen].Request.Mapping.IsPinned || m.state().Pages[pi].Phase != pageMapping {
		t.Fatalf("explicit unpin did not follow the lazy Map: %+v", stream.Queue)
	}
	f.answerTables(t)
	if !table.ready(f.q) || m.state().Pages[pi].Phase != pageShootdown {
		t.Fatal("expected shootdown only after all PTEs were acknowledged")
	}
}

func TestTemporaryRemoteMapRevokedBeforeRelease(t *testing.T) {
	f := newTableFixture(t)
	m := f.c.Middlewares.Migration
	c := f.c
	va := f.r.AllocateUnifiedMemory(f.ctx, testPageSize)
	f.answerTables(t)
	page, _ := f.p.Find(f.r.QueuePID(f.q), uint64(va))
	pi := m.pageIndex(page.PID, page.VAddr)
	m.pin(pi, page)
	pinned, _ := f.p.Find(page.PID, page.VAddr)
	c.Middlewares.PageTable.publish(mappingGroup{PID: page.PID, VAddr: page.VAddr}, pageView{Page: pinned}, 0)
	f.answerTables(t)
	f.requestDecision(t, pinned, 2)
	p := &m.state().Pages[pi]
	p.PinnedUntil = m.now()
	m.expirePins()
	if got := f.requestDecision(t, pinned, 2); got.Result != fault.Blocked || p.Phase != pageHold {
		t.Fatalf("fault during Hold: %+v, phase %d", got, p.Phase)
	}
	mf := migrationFixture{fixture: f, t: t}
	mf.step(page)
	q := c.State.PageTables.Streams[2].Queue
	if len(q) < 2 || q[len(q)-2].Request.Command != pt.Map || q[len(q)-1].Request.Command != pt.Unmap ||
		p.Phase != pageMapping || len(mf.of(page)) != 0 {
		t.Fatalf("unpin must wait for Map then Unmap before shootdown: %+v, phase %d", q, p.Phase)
	}
	f.answerTables(t)
	mf.ticks()
	mf.step(page)
	releases := mf.of(page)
	if len(releases) != 2 || p.Phase != pageRelease {
		t.Fatalf("expected two Release requests: %+v", releases)
	}
	mf.answer(releases[0])
	if p.Phase != pageRelease {
		t.Fatal("retained fault started before the final Release ACK")
	}
	mf.answer(releases[1])
	// The retained remote requester now enters migration policy.
	if p.Service != serviceMigrate || p.Phase != pageHold || p.OldPage != page {
		t.Fatalf("fault did not re-enter migration after unpin: %+v", p)
	}
}

func TestRetainedAdvisedWaiterReplaysWhileAnotherGPUIsThrottled(t *testing.T) {
	f := newTableFixtureWithGPUs(t, 3, sim.MakeBuilder().WithTaskTracking())
	o := &pageServiceObserver{}
	f.s.TaskTracker().Subscribe(o, f.c)
	m := f.c.Middlewares.Migration
	addr := f.r.AllocateUnifiedMemory(f.ctx, testPageSize)
	f.r.SetAccessedBy(f.ctx, addr, 1, 2)
	f.answerTables(t)
	page, _ := f.p.Find(f.r.QueuePID(f.q), uint64(addr))
	pi := m.pageIndex(page.PID, page.VAddr)
	p := &m.state().Pages[pi]
	m.startRelease(pi, []int{1})
	f.requestDecision(t, page, 2)
	f.requestDecision(t, page, 3)
	queued := p.RetainedTrace.ID
	p.Events = m.spec().ThrashingThreshold
	mf := migrationFixture{fixture: f, t: t}
	mf.step(page)
	mf.step(page)
	if p.Service != serviceRelease || !slices.Equal(p.Targets, []int{2}) ||
		!slices.Equal(p.Waiters, []int{3}) || len(p.Throttled) != 1 || p.Throttled[0].GPU != 3 {
		t.Fatalf("advised requester should replay; only GPU 3 should nap: %+v", p)
	}
	f.requestDecision(t, page, 1) // owner faults during the partial Release
	mf.finish(page)               // replay the owner as well; GPU 3 still waits for its nap
	if queued == 0 || p.Trace.ID != queued || p.Phase != pageIdle || len(o.ended) != 2 {
		t.Fatalf("fault task %d lost during partial replay: state %+v, ended %+v", queued, p, o.ended)
	}
	for _, child := range o.ended {
		if child.ParentID != queued || child.What != "partial release" {
			t.Fatalf("partial replay has the wrong parent: %+v", child)
		}
	}
	mf.advanceTo(m.spec().ThrashingNapNS)
	mf.finish(page) // copy reaches the page-table publication barrier
	f.answerTables(t)
	mf.ticks()
	mf.finish(page)
	if len(o.ended) != 3 || o.ended[2].ID != queued || p.Trace.ID != 0 || p.RetainedTrace.ID != 0 {
		t.Fatalf("final release did not finish the original fault task exactly once: %+v", o.ended)
	}
}

type pageServiceObserver struct {
	requests []tasks.Task
	ended    []tasks.Task
	marks    []tasks.Milestone
}

func (o *pageServiceObserver) TaskStarted(task tasks.Task) {
	if task.Kind == tasks.KindReqOut {
		o.requests = append(o.requests, task)
	}
}
func (o *pageServiceObserver) TaskEnded(task tasks.Task) {
	if task.Kind == "Page service" {
		o.ended = append(o.ended, task)
	}
}
func (*pageServiceObserver) TagAdded(tasks.Tag)                    {}
func (o *pageServiceObserver) MilestoneAdded(mark tasks.Milestone) { o.marks = append(o.marks, mark) }

// A remote fault already blocked by Hold cannot take the driver's immediate
// resolution path. Install its lazy mapping before asking that GPU to retry.
func TestRetainedPinnedFaultWaitsForItsRemoteMap(t *testing.T) {
	f := newTableFixtureWithGPUs(t, 3, sim.MakeBuilder())
	m := f.c.Middlewares.Migration
	mf := migrationFixture{fixture: f, t: t}
	addr := f.r.AllocateUnifiedMemory(f.ctx, testPageSize)
	f.answerTables(t)
	page, _ := f.p.Find(f.r.QueuePID(f.q), uint64(addr))
	pi := m.pageIndex(page.PID, page.VAddr)
	p := &m.state().Pages[pi]

	m.startPin(pi, page)
	mf.ticks()
	if rsp := f.requestDecision(t, page, 2); rsp.Result != fault.Blocked {
		t.Fatal("the fault must wait for the pin")
	}
	mf.step(page) // Hold
	f.answerTables(t)
	mf.ticks()
	mf.step(page) // shootdown
	mf.step(page) // Release of the pin starts service of the retained fault

	mf.step(page) // the retained requester's Hold has drained
	if p.Phase != pageWaitReleaseMappings || len(mf.of(page)) != 0 {
		t.Fatal("the retained fault could replay before its temporary mapping was installed")
	}
	view := f.c.State.PageTables.Views[page.PID][page.VAddr]
	if !view.Page.IsPinned || !slices.Equal(view.Lazy, []int{2}) {
		t.Fatalf("expected a temporary mapping for the waiting GPU only: %+v", view)
	}
	f.answerTables(t)
	mf.ticks()
	if p.Phase != pageRelease || !slices.Equal(p.Targets, []int{2}) {
		t.Fatal("the mapping ACK did not release the requester")
	}
	mf.step(page)

	p.PinnedUntil = m.now()
	m.expirePins()
	mf.ticks()
	mf.step(page)
	q := f.c.State.PageTables.Streams[2].Queue
	if len(q) == 0 || q[len(q)-1].Request.Command != pt.Unmap || p.Phase != pageMapping {
		t.Fatal("pin expiry must revoke the requester's temporary mapping before shootdown")
	}
}

func TestPinExpiryRetainsFaultTraceThroughItsOwnRelease(t *testing.T) {
	f := newTableFixtureWithGPUs(t, 2, sim.MakeBuilder().WithTaskTracking())
	o := &pageServiceObserver{}
	f.s.TaskTracker().Subscribe(o, f.c)
	m := f.c.Middlewares.Migration
	addr := f.r.AllocateUnifiedMemory(f.ctx, testPageSize)
	f.r.SetAccessedBy(f.ctx, addr, 1, 2)
	f.answerTables(t)
	page, _ := f.p.Find(f.r.QueuePID(f.q), uint64(addr))
	pi := m.pageIndex(page.PID, page.VAddr)
	p := &m.state().Pages[pi]
	mf := migrationFixture{fixture: f, t: t}
	m.startPin(pi, page)
	mf.ticks()
	mf.step(page)
	f.answerTables(t)
	mf.ticks()
	mf.step(page)
	f.requestDecision(t, page, 2) // late fault while pin Release is in flight
	retained := p.RetainedTrace.ID
	p.PinnedUntil = m.now()
	mf.step(page)
	expiry := p.Trace.ID
	if expiry == 0 || retained == 0 || expiry == retained || p.RetainedTrace.ID != retained {
		t.Fatalf("unpin task %d, retained waiter %d/%d", expiry, retained, p.RetainedTrace.ID)
	}
	mf.advanceTo(10)
	mf.step(page)
	f.answerTables(t)
	mf.ticks()
	mf.step(page)
	mf.advanceTo(20)
	mf.step(page) // final unpin Release ACK hands the retained fault back to service
	mf.finish(page)
	released := slices.ContainsFunc(o.marks, func(v tasks.Milestone) bool {
		return v.TaskID == expiry && v.What == "last release acknowledged"
	})
	if len(o.ended) != 2 || o.ended[0].ID != expiry || o.ended[1].ID != retained || !released {
		t.Fatalf("ended page tasks %+v; expiry %d, retained %d", o.ended, expiry, retained)
	}
}

func TestHostShootdownFollowsPTECommitAndGatesDispatch(t *testing.T) {
	f := newTableFixtureWithGPUs(t, 2, sim.MakeBuilder().WithTaskTracking())
	f.r.BeginSimulationTrace(f.s.TaskTracker(), f.c)
	defer f.r.EndSimulationTrace(f.s.TaskTracker())
	addr := f.r.AllocateMemory(f.ctx, testPageSize)
	f.answerTables(t)
	pid := f.r.QueuePID(f.q)
	f.c.State.PageTables.Dispatched[pid] = true
	f.enqueue(f.q, runtime.Command{Kind: runtime.LaunchKernel})
	o := &pageServiceObserver{}
	f.s.TaskTracker().Subscribe(o, f.c)
	f.r.Remap(f.ctx, uint64(addr), testPageSize, 1)
	table := f.c.Middlewares.PageTable
	mf := migrationFixture{fixture: f, t: t}
	table.Handle(nil)
	mf.ticks()
	if table.ready(f.q) || len(mf.outstanding()) != 0 {
		t.Fatal("host remap bypassed its PTE ACKs")
	}
	f.answerTables(t)
	mf.ticks()
	reqs := mf.outstanding()
	if len(reqs) != 2 || table.ready(f.q) {
		t.Fatalf("expected both shootdowns after PTE ACKs: %+v", reqs)
	}
	mf.answer(reqs[0])
	if table.ready(f.q) {
		t.Fatal("host dispatch bypassed the second shootdown ACK")
	}
	mf.answer(reqs[1])
	if !table.ready(f.q) || len(o.requests) != 4 {
		t.Fatalf("host remap did not finish two MMU updates and two shootdowns: %+v", o.requests)
	}
	for _, req := range o.requests {
		if req.ParentID == 0 || req.ParentID != f.r.SimulationTask() {
			t.Fatalf("host publication has wrong simulation parent: %+v", req)
		}
	}
}

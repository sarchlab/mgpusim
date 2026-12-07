package lineadapter

import (
	"bytes"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// combining is an adapter that combines the writes to a 64-byte lower line.
// The test plays the L2s above it and the lower memory below it.
type combining struct {
	t *testing.T
	s *sim.Simulation
	c *Comp
}

func combiningSpec() Spec {
	spec := DefaultSpec()
	spec.Destination, spec.CombineWrites = "MALL.Top", true
	return spec
}

func newCombining(t *testing.T, spec Spec, resources func(*sim.Simulation) Resources) combining {
	t.Helper()
	s, c := newAdapterWithSpec(t, false, spec, resources)
	return combining{t, s, c}
}

// request delivers a request of the L2 src and gives the adapter a cycle.
func (a combining) request(src messaging.RemotePort, payload any) uint64 {
	id := a.c.NewID()
	a.c.Ports.Top.Deliver(messaging.Msg{ID: id, Src: src, Payload: payload})
	modelingtest.Tick(a.c)
	return id
}

// writeback delivers the writeback of the line at 256 in which the L2 src
// dirtied the 32 bytes from first with value.
func (a combining) writeback(src messaging.RemotePort, first int, value byte) uint64 {
	data, mask := make([]byte, 128), make([]bool, 128)
	for i := first; i < first+32; i++ {
		data[i], mask[i] = value, true
	}
	return a.request(src, memprotocol.WriteReq{Address: 256, Data: data, DirtyMask: mask})
}

// lower takes the next request that the adapter sent to the lower memory,
// which must be a write.
func (a combining) lower() (messaging.Msg, memprotocol.WriteReq) {
	a.t.Helper()
	msg, ok := a.c.Ports.Bottom.RetrieveOutgoing()
	write, isWrite := msg.Payload.(memprotocol.WriteReq)
	if !ok || !isWrite {
		a.t.Fatalf("missing lower write, got %#v", msg.Payload)
	}
	return msg, write
}

func (a combining) mustSendNothing(why string) {
	a.t.Helper()
	if msg, ok := a.c.Ports.Bottom.RetrieveOutgoing(); ok {
		a.t.Fatalf("%s: sent %#v", why, msg.Payload)
	}
}

// answer acknowledges a lower write and gives the adapter a cycle.
func (a combining) answer(lower messaging.Msg) {
	a.c.Ports.Bottom.Deliver(messaging.Msg{ID: a.c.NewID(), RspTo: lower.ID, Payload: memprotocol.WriteDoneRsp{}})
	modelingtest.Tick(a.c)
}

// answered takes the answers that the adapter sent to the L2s and returns
// the requests they answer.
func (a combining) answered() []uint64 {
	var ids []uint64
	for {
		rsp, ok := a.c.Ports.Top.RetrieveOutgoing()
		if !ok {
			return ids
		}
		ids = append(ids, rsp.RspTo)
	}
}

func (a combining) mustBeIdle() {
	a.t.Helper()
	s := a.c.State
	if len(s.Parents)+len(s.Fragments)+len(s.WriteInFlight)+len(s.Waiting)+len(s.Ready)+len(s.Combined) != 0 {
		a.t.Fatalf("state left behind: %#v", s)
	}
}

func dirty(from, to int) []bool {
	mask := make([]bool, 64)
	for i := from; i < to; i++ {
		mask[i] = true
	}
	return mask
}

// Two private L2s write back one line of which each dirtied a different half
// of the first 64-byte sector. The second writeback waits for the lower writes
// of the first and leaves as one write for each lower line. Each L2 is
// answered only after all its bytes are acknowledged, and the directory
// records both writers of the sector.
func TestCombineWritebacksOfOneLineFromTwoL2s(t *testing.T) {
	a := newCombining(t, combiningSpec(), func(s *sim.Simulation) Resources {
		d := xcd.NewDirectory(s, "Directory", 2, 128, 128).WithPresence(64, 0)
		d.AddSlice(0, "L0.Bottom", "L0.Control")
		d.AddSlice(1, "L1.Bottom", "L1.Control")
		return Resources{XCDDirectory: d}
	})
	first := a.writeback("L0.Bottom", 0, 1)
	sector0, _ := a.lower()
	sector1, _ := a.lower()
	second := a.writeback("L1.Bottom", 32, 2)
	a.mustSendNothing("a writeback passed the write in flight to its line")

	a.answer(sector0)
	if got := a.answered(); got != nil {
		t.Fatalf("answered %v with a sector outstanding", got)
	}
	combined0, write := a.lower()
	if write.Address != 256 || !slices.Equal(write.DirtyMask, dirty(32, 64)) ||
		write.Data[0] != 0 || write.Data[32] != 2 || write.Data[63] != 2 {
		t.Fatalf("combined write %#v", write)
	}

	a.answer(sector1)
	if got := a.answered(); !slices.Equal(got, []uint64{first}) {
		t.Fatalf("answered %v after both sectors of the first writeback", got)
	}
	combined1, clean := a.lower()
	if clean.Address != 320 || slices.Contains(clean.DirtyMask, true) {
		t.Fatalf("combined write of the sector that the second L2 left clean: %#v", clean)
	}
	a.answer(combined0)
	if got := a.answered(); got != nil {
		t.Fatalf("answered %v before the last lower write of the second writeback", got)
	}
	a.answer(combined1)
	if got := a.answered(); !slices.Equal(got, []uint64{second}) {
		t.Fatalf("answered %v after the combined writes", got)
	}
	a.mustBeIdle()
	release := a.c.Resources.XCDDirectory.Take()
	if !slices.Equal(release.New, []int{1, 1}) || !slices.Equal(release.Peer, []int{0, 0}) ||
		!slices.Equal(release.Stale["L0.Control"], []uint64{256}) ||
		!slices.Equal(release.Stale["L1.Control"], []uint64{256}) {
		t.Fatalf("release after two writers of one sector: %v", release)
	}
}

// A fill of a line follows every write that reached the adapter before it,
// including a write that still waits for the line: an L2 that reads a line
// back while its writeback of it waits must get the bytes it wrote.
func TestFillFollowsWaitingWriteOfItsLine(t *testing.T) {
	a := newCombining(t, combiningSpec(), nil)
	line := func(value byte) memprotocol.WriteReq {
		return memprotocol.WriteReq{Address: 256, Data: bytes.Repeat([]byte{value}, 128)}
	}
	a.request("L0.Bottom", line(1))
	sector0, _ := a.lower()
	sector1, _ := a.lower()
	a.request("L1.Bottom", line(2))
	a.request("L1.Bottom", memprotocol.ReadReq{Address: 256, AccessByteSize: 128})
	a.mustSendNothing("an access passed the write in flight to its line")
	for i, inFlight := range []messaging.Msg{sector0, sector1} {
		a.answer(inFlight)
		address := uint64(256 + 64*i)
		_, write := a.lower()
		if write.Address != address || write.Data[0] != 2 || slices.Contains(write.DirtyMask, false) {
			t.Fatalf("combined write of sector %d: %#v", i, write)
		}
		msg, ok := a.c.Ports.Bottom.RetrieveOutgoing()
		read, isRead := msg.Payload.(memprotocol.ReadReq)
		if !ok || !isRead || read.Address != address {
			t.Fatalf("the fill of sector %d did not follow the waiting write: %#v", i, msg.Payload)
		}
	}
}

// Six L2s write back the same line. The five later writebacks share one
// combined write for each sector, and its acknowledgement answers them in the
// order they arrived, as the port to the L2s has room: it holds four answers.
// A checkpoint taken while two of them wait restores the rest of the group.
func TestCombinedWriteAnswersItsWritebacksAsTheUpperPortHasRoom(t *testing.T) {
	a := newCombining(t, combiningSpec(), nil)
	ids := []uint64{a.writeback("L0.Bottom", 0, 1)}
	sector0, _ := a.lower()
	sector1, _ := a.lower()
	for i := 1; i < 6; i++ {
		src := messaging.RemotePort([]string{"", "L1", "L2", "L3", "L4", "L5"}[i] + ".Bottom")
		ids = append(ids, a.writeback(src, 32, byte(i+1)))
	}
	a.mustSendNothing("a later writeback was not combined")
	if n := len(a.c.State.Waiting[256].Members); n != 5 {
		t.Fatalf("%d writebacks wait for the first sector, want 5", n)
	}
	a.answer(sector0)
	a.answer(sector1)
	combined0, write := a.lower()
	combined1, _ := a.lower()
	if write.Data[32] != 6 || !slices.Equal(write.DirtyMask, dirty(32, 64)) {
		t.Fatalf("the last writeback did not replace the bytes of the earlier ones: %#v", write)
	}
	a.answer(combined0)
	a.answer(combined1)
	if left := len(a.c.State.Combined[combined1.ID].Members); left != 2 {
		t.Fatalf("%d writebacks left to answer with the upper port full, want 2", left)
	}

	path := filepath.Join(t.TempDir(), "combined.zip")
	if err := a.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	b := newCombining(t, combiningSpec(), nil)
	if err := b.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	if got := b.answered(); !slices.Equal(got, ids[:4]) {
		t.Fatalf("answered %v before the checkpoint, want %v", got, ids[:4])
	}
	modelingtest.Tick(b.c)
	if got := b.answered(); !slices.Equal(got, ids[4:]) {
		t.Fatalf("answered %v after the checkpoint, want %v", got, ids[4:])
	}
	b.mustBeIdle()
}

// A checkpoint taken while one writeback is in flight and another waits
// restores the write in flight, the waiting bytes and both L2s to answer.
func TestCheckpointKeepsWaitingWrite(t *testing.T) {
	a := newCombining(t, combiningSpec(), nil)
	first := a.writeback("L0.Bottom", 0, 1)
	second := a.writeback("L1.Bottom", 32, 2)
	path := filepath.Join(t.TempDir(), "waiting.zip")
	if err := a.s.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	b := newCombining(t, combiningSpec(), nil)
	if err := b.s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	sector0, _ := b.lower()
	sector1, _ := b.lower()
	third := b.writeback("L2.Bottom", 16, 3)
	b.mustSendNothing("a writeback after the checkpoint passed the write in flight")
	b.answer(sector0)
	b.answer(sector1)
	combined0, write := b.lower()
	combined1, _ := b.lower()
	want := append(bytes.Repeat([]byte{0}, 16), bytes.Repeat([]byte{3}, 32)...)
	want = append(want, bytes.Repeat([]byte{2}, 16)...)
	if write.Address != 256 || !bytes.Equal(write.Data, want) || !slices.Equal(write.DirtyMask, dirty(16, 64)) {
		t.Fatalf("combined write after the checkpoint: %#v", write)
	}
	b.answer(combined0)
	b.answer(combined1)
	if got := b.answered(); !slices.Equal(got, []uint64{first, second, third}) {
		t.Fatalf("answered %v, want %v", got, []uint64{first, second, third})
	}
	b.mustBeIdle()
}

// Writebacks that wait for a line count against MaxOutstanding like any other
// request, so the bytes and fragments that the adapter holds stay bounded.
func TestCombiningAdmitsNoMoreThanMaxOutstandingRequests(t *testing.T) {
	spec := combiningSpec()
	spec.MaxOutstanding = 2
	a := newCombining(t, spec, nil)
	first := a.writeback("L0.Bottom", 0, 1)
	sector0, _ := a.lower()
	sector1, _ := a.lower()
	second := a.writeback("L1.Bottom", 32, 2)
	third := a.writeback("L2.Bottom", 64, 3)
	if _, held := a.c.Ports.Top.PeekIncoming(); !held || len(a.c.State.Parents) != 2 ||
		len(a.c.State.Waiting[256].Members) != 1 {
		t.Fatalf("a third writeback was admitted: %#v", a.c.State)
	}
	a.answer(sector0)
	a.answer(sector1)
	if _, held := a.c.Ports.Top.PeekIncoming(); held || len(a.c.State.Parents) != 2 {
		t.Fatal("the third writeback was not admitted after the first was answered")
	}
	for range 2 {
		combined0, _ := a.lower()
		combined1, _ := a.lower()
		a.answer(combined0)
		a.answer(combined1)
	}
	if got := a.answered(); !slices.Equal(got, []uint64{first, second, third}) {
		t.Fatalf("answered %v, want %v", got, []uint64{first, second, third})
	}
	a.mustBeIdle()
}

// Writes of two address spaces to one lower line do not share a write: the
// later one stays at the upper port until the waiting write has left.
func TestWritesOfTwoAddressSpacesAreNotCombined(t *testing.T) {
	a := newCombining(t, combiningSpec(), nil)
	sector := func(pid vm.PID, value byte) memprotocol.WriteReq {
		return memprotocol.WriteReq{PID: pid, Address: 256, Data: bytes.Repeat([]byte{value}, 64)}
	}
	a.request("L0.Bottom", sector(1, 1))
	inFlight, _ := a.lower()
	a.request("L1.Bottom", sector(1, 2))
	a.request("L2.Bottom", sector(2, 3))
	if _, held := a.c.Ports.Top.PeekIncoming(); !held {
		t.Fatal("a write of another address space joined the waiting write")
	}
	a.answer(inFlight)
	same, write := a.lower()
	if write.PID != 1 || write.Data[0] != 2 {
		t.Fatalf("combined write of the first address space: %#v", write)
	}
	a.mustSendNothing("the write of the other address space passed the write in flight")
	a.answer(same)
	other, write := a.lower()
	if write.PID != 2 || write.Data[0] != 3 {
		t.Fatalf("write of the other address space: %#v", write)
	}
	a.answer(other)
	if got := a.answered(); len(got) != 3 {
		t.Fatalf("answered %v", got)
	}
	a.mustBeIdle()
}

// A combined write is traced as a request of the first writeback in it, and
// ends before that writeback does. Every other task ends as without combining:
// the two sector writes of the first writeback, then that writeback.
func TestCombinedWriteIsTracedUnderItsFirstWriteback(t *testing.T) {
	s, c := newAdapterWithSpec(t, true, combiningSpec(), nil)
	a := combining{t, s, c}
	trace := &requestTrace{}
	c.TaskTracker().Subscribe(trace)
	first := a.writeback("L0.Bottom", 0, 1)
	sector0, _ := a.lower()
	sector1, _ := a.lower()
	second := a.writeback("L1.Bottom", 32, 2)
	a.answer(sector0)
	a.answer(sector1)
	combined0, _ := a.lower()
	combined1, _ := a.lower()
	a.answer(combined0)
	a.answer(combined1)
	if len(trace.ended) != 6 {
		t.Fatalf("%d tasks ended, want four lower writes and two writebacks", len(trace.ended))
	}
	var order []uint64
	for _, task := range trace.ended {
		order = append(order, task.MsgID)
	}
	want := []uint64{sector0.ID, sector1.ID, first, combined0.ID, combined1.ID, second}
	if !slices.Equal(order, want) {
		t.Fatalf("tasks ended for messages %v, want %v", order, want)
	}
	writeback := trace.ended[5]
	if writeback.Kind != tasks.KindReqIn || trace.ended[3].ParentID != writeback.ID ||
		trace.ended[4].ParentID != writeback.ID {
		t.Fatalf("combined writes %+v and %+v are not requests of %+v", trace.ended[3], trace.ended[4], writeback)
	}
	a.mustBeIdle()
}

// Without CombineWrites a second writeback of a line is forwarded at once and
// the adapter keeps no record of lower lines.
func TestWritebacksOfOneLineAreForwardedByDefault(t *testing.T) {
	spec := DefaultSpec()
	spec.Destination = "MALL.Top"
	a := newCombining(t, spec, nil)
	a.writeback("L0.Bottom", 0, 1)
	a.writeback("L1.Bottom", 32, 2)
	for i := range 4 {
		if _, ok := a.c.Ports.Bottom.RetrieveOutgoing(); !ok {
			t.Fatalf("lower write %d was held back", i)
		}
	}
	if s := a.c.State; len(s.WriteInFlight)+len(s.Waiting)+len(s.Ready)+len(s.Combined) != 0 {
		t.Fatalf("the default path tracked lower lines: %#v", s)
	}
}

// Combined writes and the fragments of the requests at the upper port share
// Width: in one cycle the adapter sends the lower memory no more requests
// than without combining. A fill that arrives in the cycle in which two
// combined writes leave is issued in the next one.
func TestCombinedWritesShareWidthWithRequests(t *testing.T) {
	spec := combiningSpec()
	spec.Width = 2
	a := newCombining(t, spec, nil)
	a.writeback("L0.Bottom", 0, 1)
	sector0, _ := a.lower()
	sector1, _ := a.lower()
	a.writeback("L1.Bottom", 32, 2)
	for _, sector := range []messaging.Msg{sector0, sector1} {
		a.c.Ports.Bottom.Deliver(messaging.Msg{ID: a.c.NewID(), RspTo: sector.ID, Payload: memprotocol.WriteDoneRsp{}})
	}
	a.request("L2.Bottom", memprotocol.ReadReq{Address: 512, AccessByteSize: 128})
	a.lower()
	a.lower()
	a.mustSendNothing("the fill was issued beyond the width that the combined writes used")
	modelingtest.Tick(a.c)
	for i := range 2 {
		msg, ok := a.c.Ports.Bottom.RetrieveOutgoing()
		if read, isRead := msg.Payload.(memprotocol.ReadReq); !ok || !isRead || read.Address != uint64(512+64*i) {
			t.Fatalf("fill fragment %d after the combined writes: %#v", i, msg.Payload)
		}
	}
}

// A combined write takes the route of the fragments of its lower line, so a
// lower line may not span two destinations: neither two stripes nor a bound
// of the range beyond which requests go to the fallback.
func TestCombiningRejectsLowerLinesAcrossDestinations(t *testing.T) {
	two := []messaging.RemotePort{"M0", "M1"}
	for name, routes := range map[string]mem.AddressMapper{
		"stripe":     {InterleavingSize: 32, Destinations: two},
		"range low":  {InterleavingSize: 64, Destinations: two, RangeLow: 32, RangeHigh: 1024, Fallback: "Remote"},
		"range high": {Destinations: two[:1], RangeHigh: 1000, Fallback: "Remote"},
	} {
		t.Run(name, func(t *testing.T) {
			spec := DefaultSpec()
			spec.CombineWrites, spec.LowerMemory = true, routes
			defer func() {
				if recover() == nil {
					t.Fatal("built an adapter whose lower lines span two destinations")
				}
			}()
			newCombining(t, spec, nil)
		})
	}
}

// With routes that keep each lower line at one destination, the combined
// write of a line goes where the fragments of the line go: to the stripe of
// the line, or to the fallback for a line beyond the range. The second
// writeback starts in the middle of the last line of the range.
func TestCombinedWriteTakesTheRouteOfItsLine(t *testing.T) {
	spec := DefaultSpec()
	spec.CombineWrites = true
	spec.LowerMemory = mem.AddressMapper{InterleavingSize: 64, Destinations: []messaging.RemotePort{"M0", "M1"},
		RangeHigh: 512, Fallback: "Remote"}
	a := newCombining(t, spec, nil)
	a.request("L0.Bottom", memprotocol.WriteReq{Address: 448, Data: bytes.Repeat([]byte{1}, 128)})
	inRange, _ := a.lower()
	beyond, _ := a.lower()
	a.request("L1.Bottom", memprotocol.WriteReq{Address: 480, Data: bytes.Repeat([]byte{2}, 64)})
	a.mustSendNothing("a writeback passed the writes in flight to its lines")
	a.answer(inRange)
	a.answer(beyond)
	for i, first := range []messaging.Msg{inRange, beyond} {
		combined, write := a.lower()
		route := []messaging.RemotePort{"M1", "Remote"}[i]
		mask := [][]bool{dirty(32, 64), dirty(0, 32)}[i]
		if first.Dst != route || combined.Dst != route ||
			write.Address != uint64(448+64*i) || !slices.Equal(write.DirtyMask, mask) {
			t.Fatalf("line %d: first write to %s, combined write to %s: %#v", i, first.Dst, combined.Dst, write)
		}
		a.answer(combined)
	}
	if got := a.answered(); len(got) != 2 {
		t.Fatalf("answered %v", got)
	}
	a.mustBeIdle()
}

package instcache

import (
	"bytes"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/messaging/twowaybuffered"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/modeling/modelingtest"
)

func TestModelingContract(t *testing.T) { modelingtest.CheckTicking(t, (*Comp)(nil), DefaultSpec()) }

// rig drives one cache cycle by cycle and plays the level below it.
type rig struct {
	t     *testing.T
	c     *Comp
	cycle uint64
	// lower are the line reads sent below and not answered yet, oldest first.
	lower []messaging.Msg
	// done are the top responses seen, by the request they answer.
	done map[uint64]messaging.Msg
	// doneAt is the cycle whose step sent each response.
	doneAt map[uint64]uint64
}

func newRig(t *testing.T, cfg Spec) *rig {
	t.Helper()
	s := sim.MakeBuilder().WithTaskTracking().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	cfg.Bottom.Destinations = []messaging.RemotePort{"L2.Top"}
	c := modeling.MakeBuilder[*Comp](cfg).WithSimulation(s).
		WithResources(Resources{Storage: mem.MakeStorageBuilder().WithSimulation(s).
			WithCapacity(cfg.Lines.ByteSize()).Build("L1I.Storage")}).Build("L1I")
	link := direct.NewConnection("Link", s, cfg.Freq)
	for _, n := range []string{"Top", "Bottom", "Control"} {
		p := twowaybuffered.MakeBuilder().WithSimulation(s).
			WithSpec(twowaybuffered.Spec{IncomingCapacity: 64, OutgoingCapacity: 64}).Build()
		c.BindPort(n, p)
		link.BindPort(p)
	}
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}

	return &rig{t: t, c: c, done: map[uint64]messaging.Msg{}, doneAt: map[uint64]uint64{}}
}

// step runs n cycles and collects what the cache sent.
func (r *rig) step(n int) {
	for range n {
		r.c.Middlewares.Pipeline.step(r.cycle)
		for {
			msg, ok := r.c.Ports.Bottom.RetrieveOutgoing()
			if !ok {
				break
			}
			r.lower = append(r.lower, msg)
		}
		for {
			msg, ok := r.c.Ports.Top.RetrieveOutgoing()
			if !ok {
				break
			}
			r.done[msg.RspTo], r.doneAt[msg.RspTo] = msg, r.cycle
		}
		r.cycle++
	}
}

func (r *rig) deliver(p messaging.Port, body any, to uint64) uint64 {
	msg := messaging.Msg{ID: r.c.NewID(), RspTo: to, Src: "Peer.Top", Dst: p.AsRemote(), Payload: body}
	p.Deliver(msg)

	return msg.ID
}

// read sends a 4-byte block read; the next step takes it.
func (r *rig) read(addr uint64) uint64 {
	return r.deliver(r.c.Ports.Top, memprotocol.ReadReq{PID: 1, Address: addr, AccessByteSize: 4}, 0)
}

// lineData is the content the lower level returns for a line: its own address
// in every 8 bytes.
func lineData(line uint64) []byte {
	b := make([]byte, 64)
	for i := range b {
		b[i] = byte(line >> (8 * (i % 8)))
	}

	return b
}

// answer returns the oldest outstanding line read; the next step receives it.
func (r *rig) answer() uint64 {
	r.t.Helper()
	if len(r.lower) == 0 {
		r.t.Fatal("no line read to answer")
	}
	msg := r.lower[0]
	r.lower = r.lower[1:]
	line := msg.Payload.(memprotocol.ReadReq).Address
	r.deliver(r.c.Ports.Bottom, memprotocol.DataReadyRsp{Data: lineData(line)}, msg.ID)

	return line
}

func (r *rig) lowerLines() []uint64 {
	lines := make([]uint64, len(r.lower))
	for i, msg := range r.lower {
		read := msg.Payload.(memprotocol.ReadReq)
		if read.AccessByteSize != 64 {
			r.t.Fatalf("line read of %d bytes", read.AccessByteSize)
		}
		lines[i] = read.Address
	}

	return lines
}

func (r *rig) control(cmd memcontrolprotocol.Command) memcontrolprotocol.Rsp {
	r.t.Helper()
	r.deliver(r.c.Ports.Control, memcontrolprotocol.Req{Command: cmd}, 0)
	for range 200 {
		r.step(1)
		if msg, ok := r.c.Ports.Control.RetrieveOutgoing(); ok {
			return msg.Payload.(memcontrolprotocol.Rsp)
		}
		if len(r.lower) > 0 {
			r.answer()
		}
	}
	r.t.Fatalf("no response to %v", cmd)

	return memcontrolprotocol.Rsp{}
}

func sequence(first uint64, n int) []uint64 {
	lines := make([]uint64, n)
	for i := range lines {
		lines[i] = first + uint64(i)*64
	}

	return lines
}

func equal(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

// A miss reads its line and the 16 lines after it, the fetched line first,
// with at most MaxFillsInFlight lines of the page below at once. Its response
// follows the line's arrival by FillLatency, and a later read of the line by
// HitLatency.
func TestMissReadsAheadAndHitsAfterwards(t *testing.T) {
	cfg := DefaultSpec()
	r := newRig(t, cfg)
	first := r.read(0x2008)
	r.step(1) // taken in cycle 0
	if len(r.lower) != 0 {
		t.Fatalf("line read %d cycles after the request, want %d", 0, cfg.MissLatency)
	}
	r.step(cfg.MissLatency)
	// Four lines leave per cycle until ten are below.
	r.step(3)
	if want := sequence(0x2000, 10); !equal(r.lowerLines(), want) {
		t.Fatalf("lines below %#x, want %#x", r.lowerLines(), want)
	}

	r.answer() // the fetched line
	arrival := r.cycle
	r.step(1)
	r.step(cfg.FillLatency)
	if msg, ok := r.done[first]; !ok || r.doneAt[first] != arrival+uint64(cfg.FillLatency) ||
		!bytes.Equal(msg.Payload.(memprotocol.DataReadyRsp).Data, lineData(0x2000)[8:12]) {
		t.Fatalf("response %+v at %d, want at %d", msg, r.doneAt[first], arrival+uint64(cfg.FillLatency))
	}
	for len(r.lower) > 0 {
		r.answer()
		r.step(1)
	}
	r.step(4)
	if c := r.c.State.Counts; c != (Counts{BlockReads: 1, Misses: 1, LineReads: 17}) {
		t.Fatalf("counts %+v", c)
	}

	again := r.read(0x2030)
	taken := r.cycle
	r.step(cfg.HitLatency + 1)
	if msg, ok := r.done[again]; !ok || r.doneAt[again] != taken+uint64(cfg.HitLatency) ||
		!bytes.Equal(msg.Payload.(memprotocol.DataReadyRsp).Data, lineData(0x2000)[0x30:0x34]) {
		t.Fatalf("hit response %+v at %d, want at %d", msg, r.doneAt[again], taken+uint64(cfg.HitLatency))
	}
	if c := r.c.State.Counts; c.Misses != 1 || c.LineReads != 17 || len(r.lower) != 0 {
		t.Fatalf("a read of a resident line with its window resident read below: %+v %#x", c, r.lowerLines())
	}
}

func TestOverlappingStreamsUseIndependentReadAheadCapacity(t *testing.T) {
	cfg := DefaultSpec()
	cfg.MaxFillsInFlight, cfg.BlocksPerWave = 2, 2
	r := newRig(t, cfg)
	r.read(0x1000)
	r.read(0x1020)
	r.read(0x2000)
	r.step(1 + cfg.MissLatency)
	if want := []uint64{0x1000, 0x2000, 0x1040, 0x2040}; !equal(r.lowerLines(), want) {
		t.Fatalf("an unrelated page changed the limit: %#x", r.lowerLines())
	}
	r.read(0x1000)
	r.step(1)
	if want := []uint64{0x1000, 0x2000, 0x1040, 0x2040, 0x1080, 0x10c0}; !equal(r.lowerLines(), want) {
		t.Fatalf("second stream did not overlap: %#x", r.lowerLines())
	}
}

// The read-ahead stops at the end of the 4 KiB page, and the in-flight limit
// holds the lines of one page: a read in another page sends its line and its
// own read-ahead while the first page waits, and an arrival frees a slot of
// its own page.
func TestReadAheadStopsAtThePageAndPagesDoNotWaitForEachOther(t *testing.T) {
	cfg := DefaultSpec()
	cfg.MaxFillsInFlight = 2
	r := newRig(t, cfg)
	r.read(0x1F40) // line 61 of its page: lines 62 and 63 follow
	r.step(1 + cfg.MissLatency)
	if want := sequence(0x1F40, 2); !equal(r.lowerLines(), want) {
		t.Fatalf("lines below %#x, want %#x", r.lowerLines(), want)
	}
	other := r.read(0x5000) // another page
	r.step(1 + cfg.MissLatency)
	if want := []uint64{0x1F40, 0x1F80, 0x5000, 0x5040}; !equal(r.lowerLines(), want) {
		t.Fatalf("lines below %#x, want %#x", r.lowerLines(), want)
	}
	for range 3 {
		r.answer()
		r.step(1)
	}
	r.step(cfg.FillLatency)
	if _, ok := r.done[other]; !ok {
		t.Fatal("no response to the second read")
	}
	// 0x1F40 and 0x1F80 arrived: 0x1FC0 went. 0x5000 arrived: 0x5080 went.
	if want := []uint64{0x5040, 0x1FC0, 0x5080}; !equal(r.lowerLines(), want) {
		t.Fatalf("lines below after three arrivals %#x, want %#x", r.lowerLines(), want)
	}
}

// A second block read of a line that is being read waits for the same read.
func TestBlockReadJoinsALineInFlight(t *testing.T) {
	cfg := DefaultSpec()
	cfg.Lines.ReadAheadLines = 0
	r := newRig(t, cfg)
	a := r.read(0x1000)
	r.step(1)
	b := r.read(0x1020)
	r.step(1 + cfg.MissLatency)
	if got := r.lowerLines(); len(got) != 1 {
		t.Fatalf("lines below %#x, want one read", got)
	}
	r.answer()
	r.step(1 + cfg.FillLatency)
	if len(r.done) != 2 || r.doneAt[a] != r.doneAt[b] {
		t.Fatalf("responses %v at %v", r.done, r.doneAt)
	}
	if c := r.c.State.Counts; c != (Counts{BlockReads: 2, Misses: 1, MissesInFlight: 1, LineReads: 1}) {
		t.Fatalf("counts %+v", c)
	}
}

// serve answers the line reads whose data is due: latency cycles after the
// rig first saw each of them, in the order they were sent.
func (r *rig) serve(due map[uint64]uint64, latency int) {
	for _, msg := range r.lower {
		if _, seen := due[msg.ID]; !seen {
			due[msg.ID] = r.cycle + uint64(latency)
		}
	}
	for len(r.lower) > 0 && due[r.lower[0].ID] <= r.cycle {
		r.answer()
	}
}

// runFetches fetches the addresses one after another against a level below
// that takes latency cycles per line. With no latency it lets every line
// arrive before the next fetch; otherwise the next fetch follows each
// response at once. It ends when no line is left to read.
func (r *rig) runFetches(fetches []uint64, latency int) {
	r.t.Helper()
	due := map[uint64]uint64{}
	for _, addr := range fetches {
		id := r.read(addr)
		for range 5000 {
			r.step(1)
			r.serve(due, latency)
			if _, done := r.done[id]; done && (latency > 0 || len(r.c.State.Fills) == 0) {
				break
			}
		}
		if _, ok := r.done[id]; !ok {
			r.t.Fatalf("fetch of %#x did not finish", addr)
		}
	}
	for range 100000 {
		if len(r.c.State.Fills) == 0 {
			return
		}
		r.step(1)
		r.serve(due, latency)
	}
	r.t.Fatal("lines left to read")
}

// The component counts what the untimed replay of its organization counts,
// whatever the level below takes: when every line arrives before the next
// fetch, and when lines take 300 cycles and queue behind the in-flight limit
// of their page.
func TestComponentCountsMatchTheReplay(t *testing.T) {
	for _, tc := range []struct {
		kernel  string
		passes  int
		latency int
	}{
		{"instruction_page_chase_8_65536", 8, 0},
		{"instruction_page_chase_32_4096", 2, 0},
		{"instruction_pointer_chase_1024_sequential", 3, 0},
		{"instruction_page_chase_8_65536", 8, 300},
		{"instruction_page_chase_32_4096", 2, 300},
		{"instruction_page_chase_16_65536", 3, 300},
	} {
		cfg := DefaultSpec()
		r := newRig(t, cfg)
		fetches := chaseKernel(t, tc.kernel).fetches(tc.passes)
		r.runFetches(fetches, tc.latency)
		want := replay(cfg.Lines, fetches)
		got := r.c.State.Counts
		if int(got.Misses) != want.misses || int(got.LineReads) != want.requests ||
			(tc.latency == 0 && got.MissesInFlight != 0) {
			t.Errorf("%s x%d, lines after %d cycles: component %+v, replay %+v",
				tc.kernel, tc.passes, tc.latency, got, want)
		}
	}
}

// Drain finishes the requests in progress, gives up the lines read ahead that
// have not gone below, and pauses. A paused cache can be invalidated; a
// running one refuses.
func TestDrainInvalidateEnable(t *testing.T) {
	cfg := DefaultSpec()
	cfg.MaxFillsInFlight = 1
	r := newRig(t, cfg)
	id := r.read(0x3000)
	r.step(1 + cfg.MissLatency)
	if rsp := r.control(memcontrolprotocol.CmdInvalidate); rsp.Success {
		t.Fatal("a running cache accepted an invalidate")
	}
	for len(r.lower) > 0 { // the rig answered while it waited for the refusal
		r.answer()
		r.step(1)
	}

	next := r.read(0x7000)
	r.step(1 + cfg.MissLatency)
	if rsp := r.control(memcontrolprotocol.CmdDrain); !rsp.Success {
		t.Fatalf("drain: %+v", rsp)
	}
	if _, ok := r.done[id]; !ok {
		t.Fatal("drain finished before the first request")
	}
	if _, ok := r.done[next]; !ok || !r.c.State.Paused || len(r.c.State.Fills) != 0 {
		t.Fatalf("drain left work: paused %v, fills %d", r.c.State.Paused, len(r.c.State.Fills))
	}
	if _, _, found := cfg.Lines.Lookup(&r.c.State.Directory, 1, 0x7000); !found {
		t.Fatal("the fetched line is not resident after the drain")
	}
	if _, _, found := cfg.Lines.Lookup(&r.c.State.Directory, 1, 0x7400); found {
		t.Fatal("a line that never went below is resident after the drain")
	}

	held := r.read(0x7000)
	r.step(cfg.HitLatency + 2)
	if _, ok := r.done[held]; ok {
		t.Fatal("a paused cache answered")
	}
	if rsp := r.control(memcontrolprotocol.CmdInvalidate); !rsp.Success {
		t.Fatalf("invalidate: %+v", rsp)
	}
	before := r.c.State.Counts.Misses
	if rsp := r.control(memcontrolprotocol.CmdEnable); !rsp.Success {
		t.Fatalf("enable: %+v", rsp)
	}
	for range 40 {
		r.step(1)
		for len(r.lower) > 0 {
			r.answer()
		}
	}
	if _, ok := r.done[held]; !ok || r.c.State.Counts.Misses != before+1 {
		t.Fatalf("after invalidate and enable: done %v, misses %d -> %d", ok, before, r.c.State.Counts.Misses)
	}
}

// A line invalidated while it is read still reaches the request that waits
// for it, and is not kept.
func TestInvalidateDuringARead(t *testing.T) {
	cfg := DefaultSpec()
	cfg.Lines.ReadAheadLines = 0
	r := newRig(t, cfg)
	id := r.read(0x9000)
	r.step(1 + cfg.MissLatency)
	r.deliver(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdPause}, 0)
	r.step(1)
	r.deliver(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdInvalidate}, 0)
	r.step(1)
	r.deliver(r.c.Ports.Control, memcontrolprotocol.Req{Command: memcontrolprotocol.CmdEnable}, 0)
	r.step(1)
	r.answer()
	r.step(2 + cfg.FillLatency)
	if _, ok := r.done[id]; !ok {
		t.Fatal("the waiting request got no data")
	}
	if _, _, found := cfg.Lines.Lookup(&r.c.State.Directory, 1, 0x9000); found {
		t.Fatal("an invalidated line is resident")
	}
	if rsp := r.control(memcontrolprotocol.CmdReset); !rsp.Success || r.c.State.Counts != (Counts{}) {
		t.Fatalf("reset: %+v, counts %+v", rsp, r.c.State.Counts)
	}
}

// A running cache drops the lines of an address filter: the request in
// progress on such a line finishes first, later ones wait for the
// acknowledgement and read the line again, and other lines stay.
func TestRunningCacheInvalidatesAddressedLines(t *testing.T) {
	cfg := DefaultSpec()
	cfg.Lines.ReadAheadLines = 0
	r := newRig(t, cfg)
	for _, addr := range []uint64{0xA000, 0xB000} {
		r.read(addr)
		r.step(1 + cfg.MissLatency)
		r.answer()
		r.step(1 + cfg.FillLatency)
	}

	busy := r.read(0xA000) // a hit in progress when the command arrives
	r.step(1)
	r.deliver(r.c.Ports.Control, memcontrolprotocol.Req{
		Command: memcontrolprotocol.CmdInvalidate, Addresses: []uint64{0xA008}}, 0)
	r.step(1)
	if _, _, found := cfg.Lines.Lookup(&r.c.State.Directory, 1, 0xA000); !found {
		t.Fatal("the line was dropped under a request in progress")
	}
	after := r.read(0xA000)
	r.step(cfg.HitLatency)
	if _, ok := r.done[busy]; !ok {
		t.Fatal("the request in progress did not finish")
	}
	if _, ok := r.done[after]; ok || len(r.lower) != 0 {
		t.Fatal("a request for the line passed the invalidation")
	}

	var rsp memcontrolprotocol.Rsp
	for range 8 {
		r.step(1)
		if msg, ok := r.c.Ports.Control.RetrieveOutgoing(); ok {
			rsp = msg.Payload.(memcontrolprotocol.Rsp)
		}
	}
	if !rsp.Success || rsp.Command != memcontrolprotocol.CmdInvalidate {
		t.Fatalf("invalidate: %+v", rsp)
	}
	if got := r.lowerLines(); len(got) != 1 || got[0] != 0xA000 {
		t.Fatalf("lines below after the invalidation %#x, want the dropped line", got)
	}
	if _, _, found := cfg.Lines.Lookup(&r.c.State.Directory, 1, 0xB000); !found {
		t.Fatal("an unaddressed line was dropped")
	}
	r.answer()
	r.step(1 + cfg.FillLatency)
	if _, ok := r.done[after]; !ok {
		t.Fatal("the request after the invalidation got no data")
	}
}

// A line takes the least recently used way of its set even when that way's
// line has not arrived: what the cache holds follows the order of the fetches,
// whatever the level below takes. The line that lost its way is still read,
// reaches the request that waits for it, and is not kept.
func TestALineInFlightCanLoseItsWay(t *testing.T) {
	cfg := DefaultSpec()
	cfg.Lines.ReadAheadLines = 0
	cfg.Lines.IndexFoldShift = 0
	r := newRig(t, cfg)
	// Five lines of one set, 256 lines apart; none of them arrives meanwhile.
	set := func(i int) uint64 { return uint64(i) * 256 * 64 }
	var ids []uint64
	for i := range 5 {
		ids = append(ids, r.read(set(i)))
		r.step(1)
	}
	r.step(cfg.MissLatency)
	if got := r.lowerLines(); len(got) != 5 {
		t.Fatalf("lines below %#x, want all five", got)
	}
	if _, _, found := cfg.Lines.Lookup(&r.c.State.Directory, 1, set(0)); found {
		t.Fatal("the first line kept its way against four later lines")
	}
	for range 5 {
		r.answer()
		r.step(1)
	}
	r.step(cfg.FillLatency)
	for i, id := range ids {
		msg, ok := r.done[id]
		if !ok || !bytes.Equal(msg.Payload.(memprotocol.DataReadyRsp).Data, lineData(set(i))[:4]) {
			t.Fatalf("request %d: %+v", i, msg)
		}
	}
	for i := range 5 {
		if _, _, found := cfg.Lines.Lookup(&r.c.State.Directory, 1, set(i)); found != (i > 0) {
			t.Fatalf("line %d resident: %v", i, found)
		}
	}
	// The line that lost its way is read again when it is fetched again.
	before := r.c.State.Counts
	r.read(set(0))
	r.step(1 + cfg.MissLatency)
	if c := r.c.State.Counts; c.Misses != before.Misses+1 || c.LineReads != before.LineReads+1 {
		t.Fatalf("counts %+v after %+v", c, before)
	}
}

func TestSharedFillWindowAcrossPages(t *testing.T) {
	cfg := DefaultSpec()
	cfg.SharedFillWindow = 2
	cfg.BlocksPerWave = 2
	r := newRig(t, cfg)
	r.read(0x1000)
	r.read(0x1020)
	r.step(cfg.MissLatency + 1)
	// Three pending blocks in total, but no page needs a second wave.
	r.read(0x2000)
	r.step(5)
	if !equal(r.lowerLines(), []uint64{0x1000, 0x1040}) {
		t.Fatalf("a redirect bypassed the window: %#x", r.lowerLines())
	}
	r.answer()
	r.step(1)
	if !equal(r.lowerLines(), []uint64{0x1040, 0x2000}) {
		t.Fatalf("demand lost priority: %#x", r.lowerLines())
	}
	r.step(cfg.FillLatency)
	hit := r.read(0x1000)
	r.step(1 + cfg.HitLatency)
	if _, ok := r.done[hit]; !ok {
		t.Fatal("a full miss window blocked a resident hit")
	}
}

func TestSharedFillWindowOverlappingWaves(t *testing.T) {
	cfg := DefaultSpec()
	cfg.SharedFillWindow = 2
	cfg.BlocksPerWave = 2
	cfg.FillLatency = 1
	r := newRig(t, cfg)
	r.read(0x1000)
	r.read(0x1020)
	r.step(cfg.MissLatency + 1)
	if len(r.lower) != 2 {
		t.Fatalf("one stream issued %d fills", len(r.lower))
	}
	r.read(0x1000)
	r.step(1)
	if len(r.lower) != 4 {
		t.Fatalf("overlapping streams issued %d fills", len(r.lower))
	}

	// The three requests finish together. Existing fills survive the
	// contraction to one window, but no new fill can issue above it.
	r.answer()
	r.step(2)
	r.answer()
	r.step(1)
	if want := []uint64{0x1080, 0x10c0, 0x1100}; !equal(r.lowerLines(), want) {
		t.Fatalf("fills after the window shrank: %#x, want %#x", r.lowerLines(), want)
	}
}

func TestReadAheadKeepsItsStartingWindowAcrossCheckpoint(t *testing.T) {
	cfg := DefaultSpec()
	cfg.Lines.ReadAheadLines = 2
	cfg.SharedFillWindow = 2
	r := newRig(t, cfg)
	r.read(0x10c0) // line 3 and its read-ahead share a window
	r.step(cfg.MissLatency + 1)
	if want := []uint64{0x10c0, 0x1100}; !equal(r.lowerLines(), want) {
		t.Fatalf("read-ahead crossed into another window: %#x", r.lowerLines())
	}

	var checkpoint bytes.Buffer
	if err := r.c.SaveCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := r.c.LoadCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}

	r.read(0x2080) // line 2 shares the full window of line 3
	r.read(0x3100) // line 4 starts in the next window and can proceed
	r.step(cfg.MissLatency + 1)
	if want := []uint64{0x10c0, 0x1100, 0x3100, 0x3140}; !equal(r.lowerLines(), want) {
		t.Fatalf("fills after restore: %#x, want %#x", r.lowerLines(), want)
	}
}

func TestSingleFillWindowWithoutReadAheadGroups(t *testing.T) {
	for _, noPage := range []bool{true, false} {
		cfg := DefaultSpec()
		cfg.SharedFillWindow = 1
		if noPage {
			cfg.Lines.ReadAheadPageBytes = 0
		} else {
			cfg.Lines.ReadAheadLines = 0
		}
		r := newRig(t, cfg)
		r.read(0x1000)
		r.read(0x2800)
		r.step(cfg.MissLatency + 1)
		if !equal(r.lowerLines(), []uint64{0x1000}) {
			t.Fatalf("expected one window for %+v, got %#x", cfg.Lines, r.lowerLines())
		}
	}
}

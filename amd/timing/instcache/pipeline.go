package instcache

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/cache"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// Handle advances the cache by one cycle.
func (m *pipeline) Handle(_ timing.Event) bool {
	return m.step(m.c.Spec.Freq.Cycle(m.c.CurrentTime()))
}

func (m *pipeline) step(now uint64) bool {
	progress := m.control(now)
	if m.c.State.Paused {
		return progress
	}
	progress = m.respond(now) || progress
	progress = m.receive(now) || progress
	progress = m.take(now) || progress

	return m.issue(now) || progress
}

func (m *pipeline) wake(cycle uint64) {
	m.c.TickAt(timing.VTimeInPicoSec(cycle) * m.c.Spec.Freq.Period())
}

// respond returns the data of the requests that are due, oldest first.
func (m *pipeline) respond(now uint64) bool {
	c := m.c
	sent := 0
	for i := 0; i < len(c.State.Requests) && sent < c.Spec.NumReqPerCycle; {
		r := &c.State.Requests[i]
		if r.Waiting || r.ReadyAt > now {
			i++
			continue
		}
		if !c.Ports.Top.CanSend() {
			break
		}
		c.Ports.Top.Send(messaging.Msg{ID: c.NewID(), RspTo: r.Msg.ID, Src: c.Ports.Top.AsRemote(),
			Dst: r.Msg.Src, Payload: memprotocol.DataReadyRsp{Data: r.Data}, TrafficBytes: 4 + len(r.Data)})
		c.TaskTracker().EndReqIn(r.Task)
		c.State.Requests = slices.Delete(c.State.Requests, i, i+1)
		sent++
	}

	return sent > 0
}

// receive takes the lines that arrive from below. A line becomes resident on
// arrival; the requests that waited for it answer FillLatency cycles later.
func (m *pipeline) receive(now uint64) bool {
	c := m.c
	taken := 0
	for ; taken < c.Spec.NumReqPerCycle; taken++ {
		msg, ok := c.Ports.Bottom.PeekIncoming()
		if !ok {
			break
		}
		data, ok := msg.Payload.(memprotocol.DataReadyRsp)
		if !ok || len(data.Data) != int(c.Spec.Lines.LineBytes()) {
			panic("instcache: unexpected response on the lower port")
		}
		c.Ports.Bottom.RetrieveIncoming()
		i := slices.IndexFunc(c.State.Fills, func(f fill) bool { return f.LowerID == msg.RspTo })
		if i < 0 {
			continue // the line of a cache that was reset meanwhile
		}
		m.arrive(c.State.Fills[i], data.Data, now)
		c.State.Fills = slices.Delete(c.State.Fills, i, i+1)
	}

	return taken > 0
}

func (m *pipeline) arrive(f fill, data []byte, now uint64) {
	c := m.c
	c.TaskTracker().EndReqOut(f.Task)
	if !f.Dropped {
		block := &c.State.Directory.Sets[f.Set].Blocks[f.Way]
		c.Resources.Storage.Write(block.CacheAddress, data)
		block.IsLocked = false
	}
	for i := range c.State.Requests {
		r := &c.State.Requests[i]
		if !r.Waiting || r.PID != f.PID || r.Line != f.Line {
			continue
		}
		off := r.Address - r.Line
		r.Data, r.Waiting = slices.Clone(data[off:off+r.Size]), false
		r.ReadyAt = now + uint64(c.Spec.FillLatency)
		m.wake(r.ReadyAt)
	}
}

// take accepts block reads from the top port. Each one looks up its line and
// keeps the lines after it resident (Organization.ReadAhead).
func (m *pipeline) take(now uint64) bool {
	c := m.c
	taken := 0
	for ; taken < c.Spec.NumReqPerCycle; taken++ {
		msg, ok := c.Ports.Top.PeekIncoming()
		if !ok {
			break
		}
		r := m.decode(msg)
		if m.holds(&r) {
			break // the control command in progress goes first
		}
		c.Ports.Top.RetrieveIncoming()
		c.State.Counts.BlockReads++
		r.Task = c.TaskTracker().StartReqIn(c, msg)
		set, way, found := c.Spec.Lines.Lookup(&c.State.Directory, r.PID, r.Line)
		m.lookup(&r, set, way, found, now)
		if m.canReadAhead(&r) {
			m.readAhead(&r, now)
		}
		c.State.Requests = append(c.State.Requests, r)
	}

	return taken > 0
}

func (m *pipeline) lookup(r *request, set, way int, found bool, now uint64) {
	c := m.c
	d := &c.State.Directory
	switch {
	case !found:
		m.startFill(r, r.Line, set, true, now)
		r.Waiting = true
		c.State.Counts.Misses++
		m.tag(r, "read-miss")
	case d.Sets[set].Blocks[way].IsLocked:
		cache.DirectoryVisit(d, set, way)
		i := slices.IndexFunc(c.State.Fills, func(f fill) bool {
			return !f.Dropped && f.Set == set && f.Way == way
		})
		c.State.Fills[i].Fetched = true
		r.Waiting = true
		c.State.Counts.MissesInFlight++
		m.tag(r, "read-mshr-hit")
	default:
		cache.DirectoryVisit(d, set, way)
		off := r.Address - r.Line
		r.Data = c.Resources.Storage.Read(d.Sets[set].Blocks[way].CacheAddress+off, r.Size)
		r.ReadyAt = now + uint64(c.Spec.HitLatency)
		m.wake(r.ReadyAt)
		m.tag(r, "read-hit")
	}
}

// canReadAhead delays the first speculative extension of a resident
// entry line until a different line is requested. Both halves of an
// entry line can hit before the wave issues its first scalar wait.
// A cold demand starts its usual read-ahead immediately.
func (m *pipeline) canReadAhead(r *request) bool {
	s := &m.c.State
	if s.AwaitingEntry {
		s.AwaitingEntry = false
		s.EntryPID, s.EntryLine, s.EntryHit = r.PID, r.Line, !r.Waiting
	}
	if s.EntryHit && !r.Waiting && s.EntryPID == r.PID && s.EntryLine == r.Line {
		return false
	}
	s.EntryHit = false
	return true
}

// readAhead keeps the lines after the request's line resident: it refreshes
// the ones that are there and starts reading the ones that are not.
func (m *pipeline) readAhead(r *request, now uint64) {
	lines := m.c.Spec.Lines
	d := &m.c.State.Directory
	for line, end := lines.ReadAhead(r.Line); line < end; line += lines.LineBytes() {
		set, way, found := lines.Lookup(d, r.PID, line)
		if found {
			cache.DirectoryVisit(d, set, way)
			continue
		}
		m.startFill(r, line, set, false, now)
	}
}

// startFill gives the line of the request's process the way that the set
// replaces next and starts reading it; fetched tells whether the request
// waits for the line. A line that was still being read into the way loses it:
// it is read all the same, as a request that the level below has taken,
// reaches the requests that wait for it and is not kept.
func (m *pipeline) startFill(r *request, line uint64, set int, fetched bool, now uint64) {
	c := m.c
	way := Victim(&c.State.Directory, set)
	if c.State.Directory.Sets[set].Blocks[way].IsLocked {
		i := slices.IndexFunc(c.State.Fills, func(f fill) bool { return !f.Dropped && f.Set == set && f.Way == way })
		c.State.Fills[i].Dropped = true
	}
	Install(&c.State.Directory, set, way, r.PID, line)
	c.State.Directory.Sets[set].Blocks[way].IsLocked = true
	f := fill{PID: r.PID, Line: line, Set: set, Way: way, Window: m.fillWindow(r.Line),
		Fetched: fetched, Parent: r.Task,
		IssueAt: now + uint64(c.Spec.MissLatency)}
	c.State.Fills = append(c.State.Fills, f)
	m.wake(f.IssueAt)
}

// fillWindow groups requests by their starting offset within a page.
// The demand and all its read-ahead use the same window, even when the
// read-ahead reaches into the next group of lines.
func (m *pipeline) fillWindow(line uint64) uint64 {
	l := m.c.Spec.Lines
	if m.c.Spec.SharedFillWindow == 0 || l.ReadAheadPageBytes == 0 || l.ReadAheadLines == 0 {
		return 0
	}

	return (line % l.ReadAheadPageBytes) / l.LineBytes() / uint64(l.ReadAheadLines)
}

// issue sends up to NumReqPerCycle lines with available capacity, in
// request order within each priority. Demand reads precede read-ahead.
// A drain sends only what requests wait for.
func (m *pipeline) issue(now uint64) bool {
	c := m.c
	if len(c.State.Fills) == 0 {
		return false
	}
	below := map[stream]int{}
	windows := map[uint64]int{}
	outstanding := 0
	for _, f := range c.State.Fills {
		if f.LowerID != 0 {
			below[m.streamOf(f.PID, f.Line)]++
			windows[f.Window]++
			outstanding++
		}
	}
	if outstanding == len(c.State.Fills) {
		return false
	}
	blocks := map[stream]int{}
	peak := m.countBlocks(blocks)
	draining := m.draining()
	sent := 0
	for _, fetched := range []bool{true, false} {
		for i := range c.State.Fills {
			f := &c.State.Fills[i]
			if f.LowerID != 0 || f.Fetched != fetched || f.IssueAt > now || (draining && !fetched) {
				continue
			}
			if sent == c.Spec.NumReqPerCycle || !c.Ports.Bottom.CanSend() {
				return sent > 0
			}
			if m.atFillLimit(c.Spec.SharedFillWindow, windows[f.Window], peak) {
				continue
			}
			s := m.streamOf(f.PID, f.Line)
			if !fetched && m.atFillLimit(c.Spec.MaxFillsInFlight, below[s], blocks[s]) {
				continue
			}
			m.send(f)
			below[s]++
			windows[f.Window]++
			sent++
		}
	}

	return sent > 0
}

// countBlocks counts pending block requests by page. A wave may cross a
// page with its earlier reads still in flight, so only the busiest page
// determines how far to scale the shared window.
func (m *pipeline) countBlocks(blocks map[stream]int) int {
	if m.c.Spec.BlocksPerWave == 0 {
		return 0
	}
	peak := 0
	for _, r := range m.c.State.Requests {
		key := m.streamOf(r.PID, r.Line)
		blocks[key]++
		peak = max(peak, blocks[key])
	}

	return peak
}

func (m *pipeline) atFillLimit(limit, below, blocks int) bool {
	if limit == 0 || below < limit {
		return false
	}
	if m.c.Spec.BlocksPerWave == 0 {
		return true
	}
	// One wave can have at most its buffer's worth of blocks pending.
	waves := 1 + (max(1, blocks)-1)/m.c.Spec.BlocksPerWave

	return below/limit >= waves
}

// stream identifies the lines that share an in-flight limit: the lines of one
// process in one read-ahead page.
type stream struct {
	pid  vm.PID
	page uint64
}

func (m *pipeline) streamOf(pid vm.PID, line uint64) stream {
	if page := m.c.Spec.Lines.ReadAheadPageBytes; page > 0 {
		return stream{pid, line / page}
	}

	return stream{}
}

func (m *pipeline) send(f *fill) {
	c := m.c
	msg := messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: c.Spec.Bottom.Find(f.Line),
		Payload:      memprotocol.ReadReq{PID: f.PID, Address: f.Line, AccessByteSize: c.Spec.Lines.LineBytes()},
		TrafficBytes: 12}
	f.LowerID = msg.ID
	c.State.Counts.LineReads++
	f.Task = c.TaskTracker().StartReqOut(c, msg, f.Parent)
	c.Ports.Bottom.Send(msg)
}

func (m *pipeline) tag(r *request, what string) {
	m.c.TaskTracker().AddTag(tasks.Tag{TaskID: r.Task, What: what})
}

// matches reports whether a control command addresses the line of the process.
func (m *pipeline) matches(r memcontrolprotocol.Req, pid vm.PID, line uint64) bool {
	if r.PID != 0 && r.PID != pid {
		return false
	}
	k := m.c.Spec.Lines.Log2BlockSize
	if r.HasRange {
		first, last := r.Range.Bounds(k)
		return first <= line && line <= last
	}
	for _, a := range r.Addresses {
		if a>>k == line>>k {
			return true
		}
	}

	return len(r.Addresses) == 0
}

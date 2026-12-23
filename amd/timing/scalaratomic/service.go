package scalaratomic

import (
	"container/heap"
	"encoding/binary"
	"slices"

	"github.com/sarchlab/akita/v5/sim/timing"
)

// Shape constants for the empirical service curves. Saturation and
// per-channel timing parameters belong to the GPU configuration.
const (
	waveLanes               = 64
	decrementGroupSectors   = 4  // Four 64-byte sectors on MI300X.
	overlappedReturnSectors = 2  // Sector lookups covered by packet setup.
	combiningWindows        = 2  // Number of active combining windows before spill.
	coldConflictCost        = 10 // Maximum extra cycles for a small hot working set.
	coldVisitCost           = 2  // Initial conflict penalty before repeated visits.
	visitsPerCycle          = 32 // Average visits per additional conflict cycle.
	replayFanIn             = 8  // Concurrent requesters served without a replay.
	replayCycles            = 2  // Added cycles per requester above replayFanIn.
)

// packetLayout groups a wave by memory-side sector for the data path
// and paired sectors for issue. It exists only for one tick.
type packetLayout struct {
	Lines             [waveLanes]int
	Unique            [waveLanes]int
	Sectors, Stripes  int
	Repeats           int
	Contended, Shared bool
	Visits            int
}

func (a *access) layout(r WaveRequest, p *packetLayout) bool {
	c := a.c
	s := &c.State.Waves
	bytes := c.Spec.Wave.LineBytes
	lookup := c.Resources.Directory.index[r.PID]
	var stripes [waveLanes]uint64
	for i, x := range r.Lanes {
		addr := x.Address &^ (bytes - 1)
		idx, ok := lookup[addr]
		if !ok {
			panic("scalaratomic: missing reservation for admitted sector")
		}
		if s.Lines[idx].Data == nil || s.Lines[idx].Refreshing {
			return false
		}
		p.Lines[i] = idx
		if slices.Contains(p.Unique[:p.Sectors], idx) {
			continue
		}
		p.Unique[p.Sectors] = idx
		p.Sectors++
		stripe := addr / (bytes * 2)
		if !slices.Contains(stripes[:p.Stripes], stripe) {
			stripes[p.Stripes] = stripe
			p.Stripes++
		}
	}
	return true
}

func (op Operation) scalarDword() bool {
	return op == Load || op == Store || op == Decrement
}

// A clean poll's refresh locks its sector. Other scalar traffic can
// proceed, preserving admission order within a sector and within a wave.
// Stop at vector packets, which can reserve many sectors at once.
func (a *access) readyScalar() int {
	c := a.c
	s := &c.State.Waves
	if !c.Spec.Wave.IndependentScalarSectors || len(s.Waiting) < 2 {
		return -1
	}
	waves := make(map[uint64]bool)
	sectors := make(map[int]bool)
	for i, entry := range s.Waiting {
		r := entry.Msg.Payload.(WaveRequest)
		if !r.Op.scalarDword() {
			break
		}
		base := r.Lanes[0].Address &^ (c.Spec.Wave.LineBytes - 1)
		idx := c.Resources.Directory.index[r.PID][base]
		line := &s.Lines[idx]
		if i == 0 && !line.Refreshing {
			break
		}
		if line.Data != nil && !line.Refreshing && !waves[r.Wave] && !sectors[idx] {
			return i
		}
		waves[r.Wave], sectors[idx] = true, true
	}
	return -1
}

func (a *access) execute() bool {
	c := a.c
	s := &c.State.Waves
	if len(s.Waiting) == 0 {
		return false
	}
	entry := s.Waiting[0]
	r := entry.Msg.Payload.(WaveRequest)
	var p packetLayout
	if !a.layout(r, &p) {
		i := a.readyScalar()
		if i < 0 {
			return false
		}
		entry = s.Waiting[i]
		r = entry.Msg.Payload.(WaveRequest)
		a.layout(r, &p)
		copy(s.Waiting[1:i+1], s.Waiting[:i])
	}

	if r.Op == Load {
		s.Lines[p.Lines[0]].Polls--
	}
	s.Waiting[0] = incoming{}
	s.Waiting = s.Waiting[1:]
	reply := completion{Wave: r.Wave, ID: entry.Msg.ID, Task: entry.Task, Dst: entry.Msg.Src}
	if r.Returns {
		reply.Reply.Old = make([]uint32, len(r.Lanes))
	}
	cfg := c.Spec.Wave
	now := c.Spec.Freq.Cycle(entry.At)
	last := s.updateWords(&cfg, now, r, &p, reply.Reply.Old)
	last = max(last, s.reserveLines(&cfg, now, r, &p))
	if r.Op == Decrement && cfg.DecrementGroupCycles > 0 {
		last = max(last, a.reserveDecrement(&cfg, &s.Lines[p.Lines[0]], r.Lanes[0].Address, now))
	}
	front := max(s.CUFree[entry.Msg.Src], now) + uint64(cfg.issueCycles(r, &p))
	s.CUFree[entry.Msg.Src] = front

	// Reserve fabric work in channel-cycles to retain fractional packet
	// intervals. Sector and word hazards can outlast fabric service.
	demand := s.fabricCost(&cfg, r, &p)
	channels := uint64(cfg.Channels)
	s.FabricFree = max(s.FabricFree, now*channels) + uint64(demand)
	done := max(last, front, s.FabricFree/channels)
	done = cfg.responseCycle(r, &p, now, last, done)
	reply.At = max(timing.VTimeInPicoSec(done)*c.Spec.Freq.Period(), c.Spec.Freq.NextTick(c.CurrentTime()))
	heap.Push(&s.Completed, reply)
	c.TickAt(reply.At)
	return true
}

func (cfg *WaveSpec) responseCycle(r WaveRequest, p *packetLayout, now, last, done uint64) uint64 {
	if !r.Returns {
		return done + uint64(cfg.PostedLatency)
	}
	notice := cfg.ReturnCycles + max(p.Sectors-int(cfg.LineBytes/4), 0)*cfg.ResponseSectorCycles
	switch {
	case r.Op == Decrement && cfg.DecrementReturnCycles > 0:
		// Only the outbound half of the round trip can overlap the
		// queue for a read-modify-write that must return the old value.
		notice = cfg.DecrementReturnCycles
		done = max(done, last+uint64(notice)/2)
	case r.Op == Load && cfg.LoadReturnCycles > 0:
		notice = cfg.LoadReturnCycles
	}
	return max(done, now+uint64(notice))
}

// The group can reserve issue bandwidth at admission while the
// sector is filling. The dword update still needs the actual data.
// Each sector holds its last group reservation. Their maximum is the
// group deadline, with the same lifetime and PID as the data.
func (a *access) reserveDecrement(cfg *WaveSpec, line *sector, addr, now uint64) uint64 {
	base := line.Key.Base &^ (decrementGroupSectors*cfg.LineBytes - 1)
	lookup := a.c.Resources.Directory.index[line.Key.PID]
	start := now * decrementGroupSectors
	for i := range uint64(decrementGroupSectors) {
		if idx, ok := lookup[base+i*cfg.LineBytes]; ok {
			start = max(start, a.c.State.Waves.Lines[idx].GroupFree)
		}
	}
	line.GroupFree = start + uint64(cfg.DecrementGroupCycles)
	done := (line.GroupFree + decrementGroupSectors - 1) / decrementGroupSectors
	// A poll of this word cannot complete before the decrement whose
	// buffered value it observes, even if the group is the bottleneck.
	ready := &line.Ready[(addr-line.Key.Base)/4]
	*ready = max(*ready, line.SectorFree, done)
	return *ready
}

// Process lanes in EXEC order. Each one sees the preceding update, even
// when the operation fails or the ISA discards the return value.
func (s *waveService) updateWords(cfg *WaveSpec, now uint64, r WaveRequest, p *packetLayout, out []uint32) uint64 {
	var last uint64
	var depth [waveLanes]int
	for i, x := range r.Lanes {
		line := &s.Lines[p.Lines[i]]
		off := x.Address - line.Key.Base
		word := line.Data[off : off+4]
		old := binary.LittleEndian.Uint32(word)
		if out != nil {
			out[i] = old
		}
		if r.Op != Load {
			value := x.Value
			if r.Op != Store {
				value = r.Op.apply(old, x.Value, x.High)
			}
			binary.LittleEndian.PutUint32(word, value)
			for k := range line.Dirty[off : off+4] {
				line.Dirty[off+uint64(k)] = true
			}
		}
		ready := &line.Ready[off/4]
		*ready = max(*ready, now) + uint64(cfg.wordCycles(r.Op))
		last = max(last, *ready)
		depth[i] = 1
		for j := i - 1; j >= 0; j-- {
			if x.Address == r.Lanes[j].Address {
				depth[i] += depth[j]
				break
			}
		}
		p.Repeats = max(p.Repeats, depth[i])
	}
	return last
}

// A sector serializes contending packets, but independent dwords
// within a packet can execute in parallel.
func (s *waveService) reserveLines(cfg *WaveSpec, now uint64, r WaveRequest, p *packetLayout) uint64 {
	var last uint64
	full := cfg.IntegerLineCycles
	switch r.Op {
	case AddF32:
		full = cfg.FloatLineCycles
	case CompareSwap:
		full = cfg.CompareLineCycles
	}
	word := cfg.wordCycles(r.Op)
	slots := len(r.Lanes) / p.Sectors
	cost := word + (full-word)*slots/int(cfg.LineBytes/4)
	if cfg.IndependentScalarSectors && r.Op.scalarDword() {
		// The issue reservation can overlap the fill. The sector
		// itself cannot serve any scalar dword before its data arrives.
		now = max(now, s.Lines[p.Lines[0]].FilledAt)
	}
	if cfg.DecrementGroupCycles > 0 && r.Op == Decrement {
		cost = word
	}
	for _, idx := range p.Unique[:p.Sectors] {
		line := &s.Lines[idx]
		if line.Owners[0] == 0 {
			line.Owners[0] = r.Wave
		}
		if line.Owners[0] != r.Wave && line.Owners[1] == 0 {
			line.Owners[1] = r.Wave
		}
		if line.Owners[0] != r.Wave && line.Owners[1] != r.Wave {
			line.Shared = true
			p.Contended = true
		}
		p.Shared = p.Shared || line.Shared
		line.References++
		p.Visits += line.References
		line.SectorFree = max(line.SectorFree, now) + uint64(cost)
		last = max(last, line.SectorFree)
	}
	p.Visits /= p.Sectors
	return last
}

func (cfg *WaveSpec) wordCycles(op Operation) int {
	if op == AddF32 {
		return cfg.FloatCycles
	}
	return cfg.IntegerCycles
}

func (cfg *WaveSpec) issueCycles(r WaveRequest, p *packetLayout) int {
	front := max(cfg.IssueCycles, (p.Stripes*cfg.AddressHalfCycles+1)/2-cfg.AddressOverlap)
	if p.Repeats > 1 {
		slot := cfg.wordCycles(r.Op) + cfg.SharedIssueGap
		if r.Returns {
			slot = max(slot, cfg.SharedReturnCycles)
		}
		front = max(front, p.Repeats*slot)
	}
	return front
}

func (s *waveService) fabricCost(cfg *WaveSpec, r WaveRequest, p *packetLayout) int {
	if r.Returns {
		if len(r.Lanes)/p.Sectors <= 1 {
			return p.Sectors * cfg.ReturnSectorCycles
		}
		return s.returnCost(cfg, r, p)
	}
	cost := cfg.SectorCycles
	if r.Op == AddF32 {
		cost = cfg.FloatSectorCycles
	}
	traffic := p.Sectors * cost
	if p.Sectors > len(r.Lanes)/int(cfg.LineBytes/4) {
		traffic += p.Sectors - p.Sectors*p.Sectors/waveLanes
	}
	return max(traffic, s.postedCost(cfg, r, p))
}

// Interpolate between the packed return path and a saturated fabric.
// With more than two issuers to a line, a wave needs a scoreboard
// allocation once while it participates in the sharing group.
func (s *waveService) returnCost(cfg *WaveSpec, r WaveRequest, p *packetLayout) int {
	packet, sector := cfg.ReturnPacketCost, cfg.PackedSectorCost
	busy, rate := cfg.HotReturnCost, cfg.BusySectorCost
	setup, shared := cfg.ClaimCost, cfg.SharedReturnCost
	switch r.Op {
	case AddF32:
		sector, busy, rate = cfg.PackedFloatCost, cfg.HotFloatCost, cfg.BusyFloatCost
		setup, shared = cfg.FloatClaimCost, cfg.SharedFloatReturnCost
	case CompareSwap:
		packet, sector = cfg.ComparePacketCost, cfg.PackedCompareCost
		busy, rate = cfg.HotCompareCost, cfg.BusyCompareCost
	}
	packed := max(packet, sector*p.Sectors)
	if r.Op == CompareSwap {
		packed = max(packet, sector*(p.Sectors-overlappedReturnSectors))
	}
	saturated := max(busy, rate*(p.Sectors-overlappedReturnSectors))
	queue := len(s.Waiting) + len(s.Completed)
	start := cfg.Channels * cfg.ReturnQueuePerChannel
	pressure := min(100, max(0, (queue-start)*100/(cfg.Channels*cfg.ReturnSaturation)))
	if r.Op == CompareSwap {
		pressure = min(pressure, len(s.Lines)*100/start)
	}
	if p.Shared {
		saturated += shared
	}
	service := packed + (saturated-packed)*pressure/100
	if p.Contended && !s.Claims[r.Wave] {
		s.Claims[r.Wave] = true
		service += setup * pressure / 100
	}
	return service
}

// Posted updates share combining capacity. Concentrating the traffic on
// few lines raises contention; spilling beyond the combining window also
// raises the packet cost. At high occupancy the input queue can absorb a
// burst until its remaining quarter fills.
func (s *waveService) postedCost(cfg *WaveSpec, r WaveRequest, p *packetLayout) int {
	active := len(s.Lines)
	window := cfg.Channels * cfg.ReturnQueuePerChannel
	issue := cfg.PostedPacketCost
	capacity := combiningWindows * window
	if active < capacity {
		issue += coldConflictCost * (capacity - active) / capacity
	} else {
		issue += min(cfg.PostedSpillCost, cfg.PostedSpillCost*(active-capacity)/(cfg.Channels*cfg.ReturnSaturation))
	}
	if active <= window {
		issue = min(issue, cfg.PostedPacketCost+coldVisitCost+p.Visits/visitsPerCycle)
	}
	if len(s.Clients) > window {
		queue := len(s.Waiting) + len(s.Completed)
		pressure := min(100, max(0, (queue-cfg.PostedSaturation*3/4)*400/cfg.PostedSaturation))
		fan := len(s.Clients) * p.Sectors / max(1, active)
		issue += min(cfg.PostedReplayCost, max(0, replayCycles*(fan-replayFanIn)))
		issue = cfg.PostedBurstCost + max(0, issue-cfg.PostedBurstCost)*pressure/100
	}
	if r.Op == AddF32 {
		// Apply the fitted FP32 factor, then reserve the last occupied
		// channel-cycle in full before pooling the channels.
		issue = (issue*cfg.PostedFloatPercent + 99) / 100
	}
	return issue
}

package scalaratomic

import (
	"container/heap"
	"encoding/binary"
	"slices"

	"github.com/sarchlab/akita/v5/sim/timing"
)

// packetLayout groups a wave by memory-side sector for the data path
// and paired sectors for issue. It exists only for one tick.
type packetLayout struct {
	Lines             [64]int
	Unique            [64]int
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
	var stripes [64]uint64
	for i, x := range r.Lanes {
		addr := x.Address &^ (bytes - 1)
		idx := lookup[addr]
		if s.Lines[idx].Data == nil {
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
		return false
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
	front := max(s.CUFree[entry.Msg.Src], now) + uint64(cfg.issueCycles(r, &p))
	s.CUFree[entry.Msg.Src] = front

	// Reserve fabric work in channel-cycles to retain fractional packet
	// intervals. Sector and word hazards can outlast fabric service.
	demand := s.fabricCost(&cfg, r, &p)
	channels := uint64(cfg.Channels)
	s.FabricFree = max(s.FabricFree, now*channels) + uint64(demand)
	done := max(last, front, s.FabricFree/channels)
	if r.Returns {
		notice := cfg.ReturnCycles + max(p.Sectors-cfg.IssueCycles, 0)*cfg.ResponseSectorCycles
		done = max(done, now+uint64(notice))
	} else {
		done += uint64(cfg.PostedLatency)
	}
	reply.At = max(timing.VTimeInPicoSec(done)*c.Spec.Freq.Period(), c.Spec.Freq.NextTick(c.CurrentTime()))
	heap.Push(&s.Completed, reply)
	c.TickAt(reply.At)
	return true
}

// Process lanes in EXEC order. Each one sees the preceding update, even
// when the operation fails or the ISA discards the return value.
func (s *waveService) updateWords(cfg *WaveSpec, now uint64, r WaveRequest, p *packetLayout, out []uint32) uint64 {
	var last uint64
	var depth [64]int
	for i, x := range r.Lanes {
		line := &s.Lines[p.Lines[i]]
		off := x.Address - line.Key.Base
		word := line.Data[off : off+4]
		old := binary.LittleEndian.Uint32(word)
		if out != nil {
			out[i] = old
		}
		binary.LittleEndian.PutUint32(word, r.Op.apply(old, x.Value, x.High))
		for k := range line.Dirty[off : off+4] {
			line.Dirty[off+uint64(k)] = true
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
	if p.Sectors > len(r.Lanes)/cfg.IssueCycles {
		traffic += p.Sectors - p.Sectors*p.Sectors/64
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
		packed = max(packet, sector*(p.Sectors-2))
	}
	saturated := max(busy, rate*(p.Sectors-2))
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
	if active < 2*window {
		issue += 10 * (2*window - active) / (2 * window)
	} else {
		issue += min(cfg.PostedSpillCost, cfg.PostedSpillCost*(active-2*window)/(cfg.Channels*cfg.ReturnSaturation))
	}
	if active <= window {
		issue = min(issue, cfg.PostedPacketCost+2+p.Visits/32)
	}
	if len(s.Clients) > window {
		queue := len(s.Waiting) + len(s.Completed)
		pressure := min(100, max(0, (queue-cfg.MaxPending*3/4)*400/cfg.MaxPending))
		fan := len(s.Clients) * p.Sectors / max(1, active)
		issue += min(cfg.PostedReplayCost, max(0, 2*(fan-8)))
		issue = cfg.PostedBurstCost + max(0, issue-cfg.PostedBurstCost)*pressure/100
	}
	if r.Op == AddF32 {
		// A fractional last service slot is occupied until its end.
		// Charge whole channel-cycles before pooling the channels.
		issue = (issue*5 + 3) / 4
	}
	return issue
}

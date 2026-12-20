package scalaratomic

import (
	"container/heap"
	"math/bits"
	"slices"

	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// WaveSpec describes a device-wide packet path. Width zero retains the
// individual request protocol. Service costs are in core cycles per
// channel unless specified otherwise.
type WaveSpec struct {
	// IndependentScalarSectors lets scalar packets advance past a
	// refresh on another sector and starts each sector's own service
	// only once its initial fill arrives.
	IndependentScalarSectors bool `json:"independent_scalar_sectors"`
	// Four decrements to an aligned group of four sectors share this
	// many cycles in parallel with sector service. Zero disables this
	// additional reservation.
	DecrementGroupCycles int `json:"decrement_group_cycles"`
	// Scalar return latencies in core cycles. Zero uses ReturnCycles.
	DecrementReturnCycles int `json:"decrement_return_cycles"`
	LoadReturnCycles      int `json:"load_return_cycles"`
	ClaimCost             int `json:"claim_cost"`
	FloatClaimCost        int `json:"float_claim_cost"`
	SharedReturnCost      int `json:"shared_return_cost"`
	SharedFloatReturnCost int `json:"shared_float_return_cost"`
	// PostedFloatPercent scales integer packet demand before rounding.
	PostedFloatPercent int `json:"posted_float_percent"`
	// PostedSaturation is the queued packet count at full pressure.
	PostedSaturation      int    `json:"posted_saturation"`
	PostedLatency         int    `json:"posted_latency"`
	AddressHalfCycles     int    `json:"address_half_cycles"`
	AddressOverlap        int    `json:"address_overlap"`
	ResponseSectorCycles  int    `json:"response_sector_cycles"`
	SharedIssueGap        int    `json:"shared_issue_gap"`
	SharedReturnCycles    int    `json:"shared_return_cycles"`
	IntegerLineCycles     int    `json:"integer_line_cycles"`
	FloatLineCycles       int    `json:"float_line_cycles"`
	CompareLineCycles     int    `json:"compare_line_cycles"`
	ReturnQueuePerChannel int    `json:"return_queue_per_channel"`
	ReturnSaturation      int    `json:"return_saturation"`
	PostedBurstCost       int    `json:"posted_burst_cost"`
	PostedPacketCost      int    `json:"posted_packet_cost"`
	PostedSpillCost       int    `json:"posted_spill_cost"`
	PostedReplayCost      int    `json:"posted_replay_cost"`
	ReturnPacketCost      int    `json:"return_packet_cost"`
	ComparePacketCost     int    `json:"compare_packet_cost"`
	HotReturnCost         int    `json:"hot_return_cost"`
	HotFloatCost          int    `json:"hot_float_cost"`
	HotCompareCost        int    `json:"hot_compare_cost"`
	PackedSectorCost      int    `json:"packed_sector_cost"`
	PackedFloatCost       int    `json:"packed_float_cost"`
	PackedCompareCost     int    `json:"packed_compare_cost"`
	BusySectorCost        int    `json:"busy_sector_cost"`
	BusyFloatCost         int    `json:"busy_float_cost"`
	BusyCompareCost       int    `json:"busy_compare_cost"`
	Width                 int    `json:"width"`
	MaxPending            int    `json:"max_pending"`
	LineBytes             uint64 `json:"line_bytes"`
	Capacity              int    `json:"capacity"`
	MemoryWidth           int    `json:"memory_width"`
	IntegerCycles         int    `json:"integer_cycles"`
	FloatCycles           int    `json:"float_cycles"`
	ReturnCycles          int    `json:"return_cycles"`
	IssueCycles           int    `json:"issue_cycles"`
	SectorCycles          int    `json:"sector_cycles"`
	FloatSectorCycles     int    `json:"float_sector_cycles"`
	ReturnSectorCycles    int    `json:"return_sector_cycles"`
	Channels              int    `json:"channels"`
}

// Operand captures a single dword operation. High is the expected
// value for compare-and-swap.
type Operand struct {
	Address     uint64
	Value, High uint32
}

// WaveRequest carries only active lanes, in ascending lane order.
type WaveRequest struct {
	Wave    uint64
	PID     vm.PID
	Op      Operation
	Mask    uint64
	Returns bool
	Lanes   []Operand
}

// Publish waits until ordered updates have reached shared memory.
type Publish struct{}
type WaveResponse struct{ Old []uint32 }

type lineKey struct {
	PID  vm.PID
	Base uint64
}
type sector struct {
	Shared     bool
	Owners     [2]uint64
	Key        lineKey
	Data       []byte
	Dirty      []bool
	Ready      []uint64
	SectorFree uint64
	FilledAt   uint64
	GroupFree  uint64 // Last decrement reservation, in quarter cycles.
	References int
	Polls      int
	Refreshing bool
}
type transfer struct {
	Index int
	Task  uint64
	Write bool
}
type incoming struct {
	Msg  messaging.Msg
	Task uint64
	At   timing.VTimeInPicoSec
}
type completion struct {
	Wave     uint64
	ID, Task uint64
	Dst      messaging.RemotePort
	At       timing.VTimeInPicoSec
	Reply    WaveResponse
}
type replies []completion

func (q replies) Len() int { return len(q) }
func (q replies) Less(i, j int) bool {
	return q[i].At < q[j].At || q[i].At == q[j].At && q[i].ID < q[j].ID
}
func (q replies) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *replies) Push(x any)   { *q = append(*q, x.(completion)) }
func (q *replies) Pop() any {
	n := len(*q) - 1
	r := (*q)[n]
	(*q)[n] = completion{}
	*q = (*q)[:n]
	return r
}

type waveService struct {
	Clients             map[uint64]int
	Claims              map[uint64]bool
	Lines               []sector
	Waiting             []incoming
	Issued              map[uint64]transfer
	Completed           replies
	NextFill, NextWrite int
	Refills             []int // Each refresh keeps its poll in Waiting until the read returns.
	Draining, Paused    bool
	CUFree              map[messaging.RemotePort]uint64
	FabricFree          uint64
}

func (s *waveService) initialize(c *Comp) {
	cfg := c.Spec.Wave
	if c.Resources.Directory == nil || c.Resources.Directory.lineBytes != cfg.LineBytes ||
		cfg.LineBytes < 8 || cfg.LineBytes&(cfg.LineBytes-1) != 0 || cfg.Capacity < 64 ||
		min(cfg.MaxPending, cfg.Width, cfg.MemoryWidth, cfg.Channels, cfg.IssueCycles,
			cfg.IntegerCycles, cfg.FloatCycles, cfg.ReturnQueuePerChannel, cfg.ReturnSaturation,
			cfg.PostedFloatPercent, cfg.PostedSaturation) < 1 ||
		min(cfg.DecrementGroupCycles, cfg.DecrementReturnCycles, cfg.LoadReturnCycles,
			cfg.ClaimCost, cfg.FloatClaimCost, cfg.SharedReturnCost, cfg.SharedFloatReturnCost,
			cfg.PostedLatency, cfg.AddressHalfCycles, cfg.AddressOverlap, cfg.ResponseSectorCycles,
			cfg.SharedIssueGap, cfg.SharedReturnCycles, cfg.IntegerLineCycles, cfg.FloatLineCycles,
			cfg.CompareLineCycles, cfg.PostedBurstCost, cfg.PostedPacketCost, cfg.PostedSpillCost,
			cfg.PostedReplayCost, cfg.ReturnPacketCost, cfg.ComparePacketCost, cfg.HotReturnCost,
			cfg.HotFloatCost, cfg.HotCompareCost, cfg.PackedSectorCost, cfg.PackedFloatCost,
			cfg.PackedCompareCost, cfg.BusySectorCost, cfg.BusyFloatCost, cfg.BusyCompareCost,
			cfg.ReturnCycles, cfg.SectorCycles, cfg.FloatSectorCycles, cfg.ReturnSectorCycles) < 0 ||
		c.Spec.Translators.Validate() != nil || len(c.Ports.Control) != 1 {
		panic("scalaratomic: invalid wave spec")
	}
	s.Clients = make(map[uint64]int)
	s.Claims = make(map[uint64]bool)
	s.Issued = make(map[uint64]transfer)
	s.CUFree = make(map[messaging.RemotePort]uint64)
}

func (a *access) tickWaves() bool {
	c := a.c
	s := &c.State.Waves
	p := a.control()
	if s.Paused {
		return p
	}
	cfg := c.Spec.Wave
	// An individual response ends the current beat. A pending individual
	// transaction alone does not throttle unrelated sector transfers.
	for range cfg.MemoryWidth {
		progress, sector := a.receive()
		p = p || progress
		if !sector {
			break
		}
	}
	for range cfg.Width {
		if !a.reply() {
			break
		}
		p = true
	}
	for range cfg.Width {
		progress, packet := a.admit()
		p = p || progress
		// End admission on any ordered request. In particular a Publish
		// acknowledgment must not be followed by a refill in this tick.
		if !packet {
			break
		}
	}
	for range cfg.Width {
		if !a.execute() {
			break
		}
		p = true
	}
	for range cfg.MemoryWidth {
		if !a.submit() {
			break
		}
		p = true
	}
	if s.Draining && s.NextWrite == len(s.Lines) && len(s.Issued) == 0 &&
		len(s.Waiting) == 0 && len(s.Completed) == 0 && len(c.State.Pending) == 0 {
		c.Resources.Directory.clear()
		clear(s.Claims)
		clear(s.Lines)
		s.Lines = s.Lines[:0]
		s.NextFill, s.NextWrite = 0, 0
		s.Draining = false
		p = true
	}
	return p
}

func (a *access) control() bool {
	c := a.c
	s := &c.State.Waves
	port := c.Ports.Control[0]
	m, ok := port.PeekIncoming()
	if !ok || !port.CanSend() {
		return false
	}
	req := m.Payload.(memcontrolprotocol.Req)
	cmd := req.Command
	switch cmd {
	case memcontrolprotocol.CmdDrain:
		if len(s.Lines) > 0 || len(c.State.Pending) > 0 {
			s.Draining = true
			return false
		}
		s.Paused = true
	case memcontrolprotocol.CmdFlush:
		// Copy maintenance uses physical ranges. The buffer is indexed by
		// virtual address, so conservatively publish all lines without
		// pausing the component for a ranged flush.
		if req.HasRange {
			if len(s.Lines) > 0 || len(c.State.Pending) > 0 {
				s.Draining = true
				return false
			}
		} else if !s.Paused {
			panic("scalaratomic: flush requires drain")
		}
	case memcontrolprotocol.CmdEnable:
		s.Paused = false
	default:
		panic("scalaratomic: unexpected control command")
	}
	port.RetrieveIncoming()
	port.Send(messaging.Msg{ID: c.NewID(), Src: port.AsRemote(), Dst: m.Src,
		RspTo: m.ID, Payload: memcontrolprotocol.Rsp{Command: cmd, Success: true}})
	return true
}

func (a *access) receive() (progress, sector bool) {
	c := a.c
	s := &c.State.Waves
	m, ok := c.Ports.Bottom.PeekIncoming()
	if !ok {
		return false, false
	}
	x, ok := s.Issued[m.RspTo]
	if !ok {
		return a.respond(), false
	}
	c.Ports.Bottom.RetrieveIncoming()
	delete(s.Issued, m.RspTo)
	c.TaskTracker().EndReqOut(x.Task)
	if !x.Write {
		line := &s.Lines[x.Index]
		// Several MALL misses can share a fill payload. Keep the atomic
		// copy private until the masked write has been published.
		data := m.Payload.(memprotocol.DataReadyRsp).Data
		if line.Refreshing {
			for i, b := range data {
				if !line.Dirty[i] {
					line.Data[i] = b
				}
			}
			line.Refreshing = false
		} else {
			line.FilledAt = c.Spec.Freq.Cycle(c.CurrentTime())
			line.Data = slices.Clone(data)
			line.Dirty = make([]bool, len(line.Data))
			line.Ready = make([]uint64, len(line.Data)/4)
		}
	}
	return true, true
}

func (a *access) reply() bool {
	c := a.c
	s := &c.State.Waves
	if len(s.Completed) == 0 || s.Completed[0].At > c.CurrentTime() || !c.Ports.Top.CanSend() {
		return false
	}
	r := heap.Pop(&s.Completed).(completion)
	s.Clients[r.Wave]--
	if s.Clients[r.Wave] == 0 {
		delete(s.Clients, r.Wave)
	}
	c.Ports.Top.Send(messaging.Msg{ID: c.NewID(), Src: c.Ports.Top.AsRemote(), Dst: r.Dst, RspTo: r.ID, Payload: r.Reply})
	c.TaskTracker().EndReqIn(r.Task)
	return true
}

func (a *access) admit() (progress, packet bool) {
	c := a.c
	s := &c.State.Waves
	cfg := c.Spec.Wave
	if s.Draining || len(s.Waiting)+len(s.Completed) >= cfg.MaxPending {
		return false, false
	}
	m, ok := c.Ports.Top.PeekIncoming()
	if !ok {
		return false, false
	}
	r, wave := m.Payload.(WaveRequest)
	if !wave {
		return a.admitOrdered(m), false
	}
	if a.hasPendingLine(r) {
		return false, false
	}
	if len(s.Lines)+len(r.Lanes) > cfg.Capacity && a.exceedsCapacity(r) {
		s.Draining = true
		return false, false
	}
	if !r.valid() {
		panic("scalaratomic: invalid wave packet")
	}
	if r.Op == Load && !a.preparePoll(r) {
		return false, false
	}
	a.reserve(r)
	c.Ports.Top.RetrieveIncoming()
	s.Clients[r.Wave]++
	s.Waiting = append(s.Waiting, incoming{Msg: m, Task: c.TaskTracker().StartReqIn(c, m), At: c.CurrentTime()})
	return true, true
}

// Only dirty dwords are authoritative in the buffer. An earlier vector
// store can reach memory after the first sector fill. Refresh clean polls
// and combine those that arrive while the read is still in flight.
func (a *access) preparePoll(r WaveRequest) bool {
	c := a.c
	s := &c.State.Waves
	addr := r.Lanes[0].Address
	idx, ok := c.Resources.Directory.index[r.PID][addr&^(c.Spec.Wave.LineBytes-1)]
	if !ok {
		return true
	}
	line := &s.Lines[idx]
	if line.Data == nil || line.Dirty[addr-line.Key.Base] || line.Refreshing {
		return true
	}
	// Let older polls consume their answer before requesting the next
	// snapshot, even if new readers arrive on every cycle.
	if line.Polls > 0 {
		return false
	}
	line.Refreshing = true
	s.Refills = append(s.Refills, idx)
	return true
}

func (r WaveRequest) valid() bool {
	if len(r.Lanes) != bits.OnesCount64(r.Mask) || len(r.Lanes) == 0 {
		return false
	}
	switch r.Op {
	case Add, AddF32, CompareSwap, UnsignedMin:
		return true
	case Load, Store:
		return r.Mask == 1 && r.Returns == (r.Op == Load)
	case Decrement:
		return r.Mask == 1
	}
	return false
}

func (a *access) submit() bool {
	c := a.c
	s := &c.State.Waves
	if !c.Ports.Bottom.CanSend() {
		return false
	}
	idx := s.NextFill
	write := idx >= len(s.Lines) && len(s.Refills) == 0
	if len(s.Refills) > 0 {
		idx = s.Refills[0]
		s.Refills = s.Refills[1:]
	} else if write {
		if !s.Draining || len(s.Waiting) > 0 || len(s.Completed) > 0 || s.NextWrite >= len(s.Lines) {
			return false
		}
		idx = s.NextWrite
		s.NextWrite++
	} else {
		s.NextFill++
	}
	line := s.Lines[idx]
	if write && !slices.Contains(line.Dirty, true) {
		// A sector reserved only by scalar loads has nothing to publish.
		return true
	}
	dst := c.Spec.Translators.Find(line.Key.Base)
	msg := messaging.Msg{ID: c.NewID(), Src: c.Ports.Bottom.AsRemote(), Dst: dst}
	if write {
		msg.Payload = memprotocol.WriteReq{Address: line.Key.Base, PID: line.Key.PID, Data: line.Data, DirtyMask: line.Dirty}
	} else {
		msg.Payload = memprotocol.ReadReq{Address: line.Key.Base, PID: line.Key.PID, AccessByteSize: c.Spec.Wave.LineBytes}
	}
	s.Issued[msg.ID] = transfer{Index: idx, Task: c.TaskTracker().StartReqOut(c, msg, 0), Write: write}
	c.Ports.Bottom.Send(msg)
	return true
}

// An ordinary coherent request and an atomic packet can overlap on
// different lines. Keep the whole line locked across a fill so no packet
// can observe a torn pair or miss the second half of a pending update.
func (a *access) hasPendingLine(r WaveRequest) bool {
	mask := a.c.Spec.Wave.LineBytes - 1
	for _, t := range a.c.State.Pending {
		if r.PID != t.Request.PID {
			continue
		}
		for _, lane := range r.Lanes {
			if lane.Address&^mask == t.Request.Address&^mask {
				return true
			}
		}
	}
	return false
}

// Publish dirty sectors before a conflicting scalar or aligned pair.
func (a *access) admitOrdered(m messaging.Msg) bool {
	c := a.c
	if r, ok := m.Payload.(Request); ok && !c.Resources.Directory.Overlaps(r.PID, r.Address, r.width()) {
		return a.issue()
	}
	if len(c.State.Waves.Lines) > 0 {
		c.State.Waves.Draining = true
		return false
	}
	if _, ok := m.Payload.(Publish); !ok {
		panic("scalaratomic: unknown ordered request")
	}
	if !c.Ports.Top.CanSend() || len(c.State.Pending) != 0 {
		return false
	}
	c.Ports.Top.RetrieveIncoming()
	task := c.TaskTracker().StartReqIn(c, m)
	c.Ports.Top.Send(messaging.Msg{ID: c.NewID(), Src: c.Ports.Top.AsRemote(), Dst: m.Src,
		RspTo: m.ID, Payload: Response{}})
	c.TaskTracker().EndReqIn(task)
	return true
}

// Account for shared addresses at the capacity boundary. Incoming
// hits on a full buffer can still be combined until a miss forces eviction.
func (a *access) exceedsCapacity(r WaveRequest) bool {
	c := a.c
	cfg := c.Spec.Wave
	index := c.Resources.Directory.index[r.PID]
	missing := make(map[uint64]struct{})
	for _, x := range r.Lanes {
		base := x.Address &^ (cfg.LineBytes - 1)
		if _, ok := index[base]; !ok {
			missing[base] = struct{}{}
		}
	}
	return len(c.State.Waves.Lines)+len(missing) > cfg.Capacity
}

func (a *access) reserve(r WaveRequest) {
	c := a.c
	s := &c.State.Waves
	cfg := c.Spec.Wave
	d := c.Resources.Directory
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active.Store(true)
	if d.index[r.PID] == nil {
		d.index[r.PID] = make(map[uint64]int)
	}
	for _, lane := range r.Lanes {
		if lane.Address%4 != 0 {
			panic("scalaratomic: unaligned wave atomic")
		}
		k := lineKey{r.PID, lane.Address &^ (cfg.LineBytes - 1)}
		if _, found := d.index[k.PID][k.Base]; !found {
			d.index[k.PID][k.Base] = len(s.Lines)
			s.Lines = append(s.Lines, sector{Key: k})
		}
		if r.Op == Load {
			s.Lines[d.index[k.PID][k.Base]].Polls++
		}
	}
}

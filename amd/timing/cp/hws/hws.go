// Package hws models the queue scheduler, ACEs and shared work-group issue
// resources of one XCD. Global launch ordering and fences remain at the CP.
package hws

import (
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/sampling"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/dispatching"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/resource"
)

// StartupProfile holds the per-XCD delays in ns for one acquire scope.
type StartupProfile struct {
	Cold   uint64 `json:"cold"`
	Reuse  uint64 `json:"reuse"`
	Switch uint64 `json:"switch"`
}

type Spec struct {
	ScopedStartup bool           `json:"scoped_startup"`
	AgentNS       StartupProfile `json:"agent_ns"`
	SystemNS      StartupProfile `json:"system_ns"`

	Freq           timing.Freq         `json:"freq"`
	Die            int                 `json:"die"`
	NumDies        int                 `json:"num_dies"`
	NumACEs        int                 `json:"num_aces"`
	QueuesPerACE   int                 `json:"queues_per_ace"`
	CUs            []resource.CUConfig `json:"cus"`
	CUsPerSE       []int               `json:"cus_per_se"` // In issue order. Empty selects CursorStride.
	FirstSE        int                 `json:"first_se"`
	FirstCU        []int               `json:"first_cu,omitempty"`
	FirstDelayNS   uint64              `json:"first_delay_ns"`
	ReuseDelayNS   uint64              `json:"reuse_delay_ns"`
	SwitchDelayNS  uint64              `json:"switch_delay_ns"`
	WakeDelayNS    uint64              `json:"wake_delay_ns"`
	CursorStride   int                 `json:"cursor_stride"`
	MinWGCycles    int                 `json:"min_wg_cycles"`
	WaveCycles     int                 `json:"wave_cycles"`
	WavesPerPeriod int                 `json:"waves_per_period"`
}

func DefaultSpec() Spec {
	return Spec{Freq: timing.GHz, NumDies: 1, NumACEs: 1, QueuesPerACE: 1,
		MinWGCycles: 1, WaveCycles: 1, WavesPerPeriod: 1}
}

type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Resources struct{ Sampler *sampling.SampledEngine }
type Ports struct {
	ToCP  messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.hws"`
	ToCUs messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.cp"`
}

type State struct {
	ACEs      []ACE
	NextACE   int
	NextIssue timing.VTimeInPicoSec
	CUs       []resource.CUState
	Pending   map[uint64]Work
}
type ACE struct {
	Slots    []Slot
	NextSlot int
}
type Slot struct {
	QueueID       uint64
	Stripe        int
	Ready         timing.VTimeInPicoSec
	LaunchID      int
	Request, Task uint64
	Reply         messaging.RemotePort
	PID           vm.PID
	Preload       kernels.KernargPreload
	Partition     dispatching.PartitionState
	Completed     int
	First, Last   timing.VTimeInPicoSec
	NextStart     int
	Rotation      dispatching.Rotation
}
type Work struct {
	ACE, Slot int
	Task      uint64
	Location  dispatching.Location
}

func (s *State) Initialize(c *Comp) {
	spec := c.Spec
	if spec.NumACEs < 1 || spec.QueuesPerACE < 1 || spec.NumDies < 1 || spec.Die < 0 || spec.Die >= spec.NumDies ||
		len(spec.CUs) == 0 || spec.MinWGCycles < 1 || spec.WaveCycles < 1 || spec.WavesPerPeriod < 1 ||
		spec.CursorStride < 0 {
		panic("hws: invalid topology or shared issue rate")
	}
	s.CUs = resource.InitialState(spec.CUs)
	s.Pending = make(map[uint64]Work)
	s.ACEs = make([]ACE, spec.NumACEs)
	for i := range s.ACEs {
		s.ACEs[i].Slots = make([]Slot, spec.QueuesPerACE)
		for j := range s.ACEs[i].Slots {
			s.ACEs[i].Slots[j].Rotation = spec.newRotation()
		}
	}
}

func (s Spec) newRotation() dispatching.Rotation {
	r := dispatching.NewRotation(s.CUsPerSE, len(s.CUs))
	if s.FirstSE < 0 || s.FirstSE >= max(1, len(s.CUsPerSE)) ||
		len(s.FirstCU) != 0 && len(s.FirstCU) != len(s.CUsPerSE) {
		panic("hws: invalid initial shader engine or cursor count")
	}
	r.NextSE = s.FirstSE
	for se, cu := range s.FirstCU {
		if cu < 0 || cu >= s.CUsPerSE[se] {
			panic("hws: invalid initial CU")
		}
		r.NextCU[se] = cu
	}
	return r
}

type Middlewares struct{ Scheduler *scheduler }
type scheduler struct {
	c    *Comp
	pool resource.CUResourcePool
}

func (m *Middlewares) Initialize(c *Comp) {
	m.Scheduler = &scheduler{c: c, pool: resource.Bind(c.Spec.CUs, func() *[]resource.CUState { return &c.State.CUs })}
}
func (m *scheduler) Handle(timing.Event) bool {
	progress := m.accept()
	progress = m.issue() || progress
	for range 8 {
		if !m.retire() {
			break
		}
		progress = true
	}
	return m.reply() || progress
}

// Queue IDs are one-based. Static striping keeps one stream on the same ACE.
// Oversubscribed slots apply backpressure until their occupant retires.
func (m *scheduler) accept() bool {
	c := m.c
	msg, ok := c.Ports.ToCP.PeekIncoming()
	if !ok {
		return false
	}
	launch := msg.Payload.(protocol.XCDLaunch)
	id := max(launch.QueueID, 1) - 1
	ace := &c.State.ACEs[id%uint64(c.Spec.NumACEs)]
	slot := &ace.Slots[id/uint64(c.Spec.NumACEs)%uint64(len(ace.Slots))]
	if slot.Request != 0 {
		return false
	}
	stripe := (c.Spec.Die + c.Spec.NumDies - launch.FirstXCD) % c.Spec.NumDies
	n := dispatching.PartitionCount(launch.Grid.NumWG, c.Spec.NumDies, stripe)
	if n <= 0 {
		panic("hws: empty partition")
	}
	delay := c.Spec.startupDelay(&launch, slot.QueueID)
	ready := c.Spec.Freq.ThisTick(max(c.CurrentTime(), launch.NotBefore) + timing.VTimeInPicoSec(delay*1000))
	if ready > c.CurrentTime() {
		c.TickAt(ready)
	}
	slot.Rotation.StartGrid()
	*slot = Slot{Request: msg.ID, Reply: msg.Src, PID: launch.PID, Preload: launch.Preload,
		Stripe: stripe, QueueID: launch.QueueID, Ready: ready,
		LaunchID:  launch.LaunchID,
		Task:      c.TaskTracker().StartReqIn(c, msg),
		Rotation:  slot.Rotation,
		Partition: dispatching.PartitionState{Grid: launch.Grid, Count: n, NextCU: slot.NextStart}}
	c.Ports.ToCP.RetrieveIncoming()
	return true
}

func (s *Spec) startupDelay(launch *protocol.XCDLaunch, resident uint64) uint64 {
	// Standalone HWS instances decide residency without CP history.
	if launch.Startup == protocol.XCDAuto {
		if resident != 0 && resident == launch.QueueID {
			return s.ReuseDelayNS
		}
		return s.FirstDelayNS
	}
	profile := StartupProfile{Cold: s.FirstDelayNS, Reuse: s.ReuseDelayNS, Switch: s.SwitchDelayNS}
	// The controlled probe changed only the incoming acquire. Neither
	// release scope nor a later completion barrier selects this profile.
	if s.ScopedStartup && launch.Grid.Packet.Present {
		scope, _ := launch.Grid.Packet.Packet.AcquireFence()
		switch scope {
		case kernels.FenceScopeAgent:
			profile = s.AgentNS
		case kernels.FenceScopeSystem:
			profile = s.SystemNS
		}
	}
	switch launch.Startup {
	case protocol.XCDReuse:
		return profile.Reuse
	case protocol.XCDSwitch:
		return profile.Switch
	case protocol.XCDWake:
		return profile.Cold + s.WakeDelayNS
	default:
		return profile.Cold
	}
}

// All ACEs share one SPI issue budget. Rotate only after a successful issue.
func (m *scheduler) issue() bool {
	c := m.c
	s := &c.State
	if c.CurrentTime() < s.NextIssue || !c.Ports.ToCUs.CanSend() {
		return false
	}
	for a := range s.ACEs {
		i := (s.NextACE + a) % len(s.ACEs)
		ace := &s.ACEs[i]
		for b := range ace.Slots {
			j := (ace.NextSlot + b) % len(ace.Slots)
			slot := &ace.Slots[j]
			if slot.Partition.Dispatched >= slot.Partition.Count || c.CurrentTime() < slot.Ready {
				continue
			}
			loc := slot.Partition.ReserveLocal(slot.Stripe, c.Spec.NumDies, c, m.pool,
				c.Spec.CUsPerSE, &slot.Rotation)
			if !loc.Valid {
				continue
			}
			m.send(i, j, loc)
			ace.NextSlot = (j + 1) % len(ace.Slots)
			s.NextACE = (i + 1) % len(s.ACEs)
			return true
		}
	}
	return false
}

func (m *scheduler) send(i, j int, loc dispatching.Location) {
	c := m.c
	slot := &c.State.ACEs[i].Slots[j]
	if slot.Partition.Dispatched == 1 {
		slot.First = c.CurrentTime()
	}
	loc.WG.Packet.Preload = slot.Preload
	req := messaging.Msg{ID: c.NewID(), Src: c.Ports.ToCUs.AsRemote(), Dst: loc.CU,
		Payload: protocol.MapWGReq{WorkGroup: loc.WG, PID: slot.PID,
			LaunchID: slot.LaunchID, Wavefronts: loc.Locations}}
	c.State.Pending[req.ID] = Work{ACE: i, Slot: j, Location: loc, Task: c.TaskTracker().StartReqOut(c, req, slot.Task)}
	c.Ports.ToCUs.Send(req)
	width := c.Spec.WavesPerPeriod
	cycles := max(c.Spec.MinWGCycles, (len(loc.Locations)*c.Spec.WaveCycles+width-1)/width)
	c.State.NextIssue = c.Spec.Freq.NCyclesLater(cycles, c.CurrentTime())
	c.TickAt(c.State.NextIssue)
}

func (m *scheduler) retire() bool {
	c := m.c
	msg, ok := c.Ports.ToCUs.PeekIncoming()
	if !ok {
		return false
	}
	done := msg.Payload.(protocol.WGCompletionMsg)
	for _, id := range done.RspToIDs {
		w, ok := c.State.Pending[id]
		if !ok {
			panic("hws: unknown work-group response")
		}
		wg, err := w.Location.WG.Restore()
		if err != nil {
			panic(err)
		}
		m.pool.GetCU(w.Location.CUID).FreeResourcesForWG(wg)
		dispatching.CollectSamplingData(c.Resources.Sampler, w.Location.Locations, done.Timings)
		slot := &c.State.ACEs[w.ACE].Slots[w.Slot]
		slot.Completed++
		slot.Last = c.CurrentTime()
		c.TaskTracker().EndReqOut(w.Task)
		delete(c.State.Pending, id)
	}
	c.Ports.ToCUs.RetrieveIncoming()
	return true
}

func (m *scheduler) reply() bool {
	c := m.c
	for i := range c.State.ACEs {
		for j := range c.State.ACEs[i].Slots {
			slot := &c.State.ACEs[i].Slots[j]
			if slot.Request == 0 || slot.Completed != slot.Partition.Count {
				continue
			}
			if !c.Ports.ToCP.CanSend() {
				return false
			}
			c.Ports.ToCP.Send(messaging.Msg{ID: c.NewID(), Src: c.Ports.ToCP.AsRemote(), Dst: slot.Reply,
				RspTo: slot.Request, Payload: protocol.XCDDone{First: slot.First, Last: slot.Last}})
			c.TaskTracker().EndReqIn(slot.Task)
			*slot = Slot{Rotation: slot.Rotation, QueueID: slot.QueueID,
				NextStart: slot.Partition.NextStart(c.Spec.CursorStride, len(c.Spec.CUs))}
			return true
		}
	}
	return false
}

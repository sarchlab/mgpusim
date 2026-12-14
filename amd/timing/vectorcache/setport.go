package vectorcache

import (
	"slices"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"
)

// Each directory set has one port for the lines it does not serve from a
// resident copy: the lines of a store, non-temporal reads and optional temporal fills. The
// port takes them in the order of their directory issue, one at a time, while
// the lower cache works on the same access. An access is answered upward once
// both are done.

// storePort records the turns the lines of one store instruction have had,
// from its first member until its last member has arrived. A member can
// arrive after an earlier member of its line has been released and answered.
type storePort struct {
	Seen  int // members of the instruction that have arrived
	Lines []storePortLine
}

type storePortLine struct {
	PID    vm.PID
	Line   uint64
	DoneAt uint64
}

// takeSetPort queues t behind the earlier lines of its set.
func (m *pipeline) takeSetPort(t *transaction, now uint64) {
	v := m.c.Spec
	cycles := v.SetPortReadCycles
	if t.Write {
		cycles = v.SetPortStoreCycles
	}
	if cycles == 0 {
		return
	}
	w, sectored := t.Request.Payload.(vectorcacheprotocol.SectorWriteReq)
	if !sectored || w.Sectors[0].Store == 0 {
		t.PortDoneAt = m.reserveSetPort(t.Line, cycles, now)
		return
	}
	// Several members of one store instruction can carry bytes of one line.
	// The port takes that line once.
	s := &m.c.State
	store := w.Sectors[0]
	p := s.StorePorts[store.Store]
	i := slices.IndexFunc(p.Lines, func(l storePortLine) bool { return l.PID == t.PID && l.Line == t.Line })
	if i < 0 {
		i = len(p.Lines)
		p.Lines = append(p.Lines, storePortLine{PID: t.PID, Line: t.Line, DoneAt: m.reserveSetPort(t.Line, cycles, now)})
	}
	t.PortDoneAt = p.Lines[i].DoneAt
	p.Seen++
	if p.Seen == store.StoreMembers {
		delete(s.StorePorts, store.Store)
		return
	}
	if s.StorePorts == nil {
		s.StorePorts = make(map[uint64]storePort)
	}
	s.StorePorts[store.Store] = p
}

// reserveSetPort gives the set of a line its next turn and returns the cycle
// in which that turn ends.
func (m *pipeline) reserveSetPort(line uint64, cycles int, now uint64) uint64 {
	v := m.c.Spec
	free := &m.c.State.SetPortFreeAt[v.SetIndexing.SetID(line, 1<<v.Log2BlockSize, v.NumSets)]
	*free = max(*free, now) + uint64(cycles)
	m.wake(*free)
	return *free
}

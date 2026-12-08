package vectorcache

import "github.com/sarchlab/mgpusim/v5/amd/timing/internal/vectorcacheprotocol"

// Each directory set has one port for the lines it does not serve from a
// resident copy: the lines of a store and the lines read around the cache. The
// port takes them in the order of their directory issue, one at a time, while
// the lower cache works on the same access. An access is answered upward once
// both are done.

// takeSetPort queues t behind the earlier lines of its set.
func (m *pipeline) takeSetPort(t *transaction, now uint64) {
	v := m.c.Spec
	cycles := v.SetPortReadCycles
	if t.Write {
		cycles = v.SetPortStoreCycles
	}
	if w, ok := t.Request.Payload.(vectorcacheprotocol.SectorWriteReq); ok && w.Sectors[0].Store != 0 {
		// Several members of one store instruction can carry bytes of one
		// line. The port takes that line once, unless an early release has
		// already answered the member that took it.
		t.Store = w.Sectors[0].Store
		for i := range m.c.State.Active {
			o := &m.c.State.Active[i]
			if o.Store == t.Store && o.PID == t.PID && o.Line == t.Line && o.PortDoneAt != 0 {
				t.PortDoneAt = o.PortDoneAt
				return
			}
		}
	}
	if cycles == 0 {
		return
	}
	free := &m.c.State.SetPortFreeAt[v.SetIndexing.SetID(t.Line, 1<<v.Log2BlockSize, v.NumSets)]
	*free = max(*free, now) + uint64(cycles)
	t.PortDoneAt = *free
	m.wake(*free)
}

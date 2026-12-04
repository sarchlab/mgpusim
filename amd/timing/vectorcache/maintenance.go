package vectorcache

import (
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
)

// Preserve the ordinary L1 control-port contract for clients invalidating a
// physical range while unrelated traffic is running. An invalidate shares the lookup
// width and latency of a demand access.
// A large range scans each set once, limiting work to the size of this L1.
type maintenance struct {
	Jobs               []maintenanceLookup
	Issued, Finished   int
	Drained, SweepSets bool
	Task               uint64
}
type maintenanceLookup struct{ Key, ReadyAt uint64 }

func (m *pipeline) planMaintenance(msg messaging.Msg, r memcontrolprotocol.Req) maintenance {
	c := m.c
	op := maintenance{Task: c.TaskTracker().StartReqIn(c, msg)}
	k := c.Spec.Log2BlockSize
	if r.HasRange {
		first, last := r.Range.Bounds(k)
		count := (last - first) >> k
		if count >= uint64(c.Spec.NumSets) {
			op.SweepSets = true
			for i := range c.Spec.NumSets {
				op.Jobs = append(op.Jobs, maintenanceLookup{Key: uint64(i)})
			}
		} else {
			for i := uint64(0); i <= count; i++ {
				op.Jobs = append(op.Jobs, maintenanceLookup{Key: first + (i << k)})
			}
		}
	} else {
		seen := make(map[uint64]bool, len(r.Addresses))
		for _, a := range r.Addresses {
			line := a >> k << k
			if !seen[line] {
				seen[line] = true
				op.Jobs = append(op.Jobs, maintenanceLookup{Key: line})
			}
		}
	}
	return op
}

func (m *pipeline) issueMaintenance(now uint64) int {
	c := m.c
	op := &c.State.Maintenance
	if len(op.Jobs) == 0 {
		return 0
	}
	r := c.State.Control.Payload.(memcontrolprotocol.Req)
	if !op.Drained {
		for i := range c.State.Active {
			t := &c.State.Active[i]
			if !t.Deferred && m.matches(r, t.PID, t.Line) {
				return 0
			}
		}
		op.Drained = true
	}
	for op.Finished < op.Issued && op.Jobs[op.Finished].ReadyAt <= now {
		key := op.Jobs[op.Finished].Key
		set := int(key)
		if !op.SweepSets {
			set = c.Spec.SetIndexing.SetID(key, 1<<c.Spec.Log2BlockSize, c.Spec.NumSets)
		}
		for i := range c.State.Directory.Sets[set].Blocks {
			b := &c.State.Directory.Sets[set].Blocks[i]
			if b.IsValid && (op.SweepSets || b.Tag == key) && m.matches(r, vm.PID(b.PID), b.Tag) {
				b.IsValid = false
			}
		}
		op.Finished++
		if op.Finished == len(op.Jobs) {
			m.wake(now + 1)
		}
	}
	n := min(len(op.Jobs)-op.Issued, c.Spec.NumReqPerCycle)
	for i := range n {
		op.Jobs[op.Issued+i].ReadyAt = now + uint64(c.Spec.DirLatency)
	}
	op.Issued += n
	if n > 0 {
		m.wake(now + uint64(c.Spec.DirLatency))
	}
	return n
}

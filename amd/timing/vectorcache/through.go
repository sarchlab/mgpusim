package vectorcache

import "github.com/sarchlab/akita/v5/sim/messaging"

// An off-device store already goes to the owner's shared memory over RDMA.
func (m *pipeline) localThrough(addr uint64) bool {
	v := m.c.Spec.ThroughMemory
	return len(v.Destinations) > 0 && (v.RangeHigh == 0 || addr >= v.RangeLow && addr < v.RangeHigh)
}

// Each shared-path packet uses a credit until its own response arrives.
// Private L2 completions are independent of the publication queue.
func (m *pipeline) throughReady() bool {
	c := m.c
	return (c.Spec.ThroughEntries == 0 || c.State.ThroughInFlight < c.Spec.ThroughEntries) &&
		c.Ports.Through[0].CanSend()
}

// Publish a scoped sector in parallel with the private update. Akita's
// writeback cache cannot mark that update clean, so it can write the bytes
// again at eviction or release. Both copies must finish before the CU gets
// its acknowledgement, including for masked writes.
func (m *pipeline) sendThrough(w *sectorWrite) {
	c := m.c
	p := c.Ports.Through[0]
	msg := messaging.Msg{ID: c.NewID(), Src: p.AsRemote(), Dst: c.Spec.ThroughMemory.Find(w.Write.Address),
		Payload: w.Write, TrafficBytes: 12 + len(w.Write.Data)}
	w.ThroughID = msg.ID
	c.State.ThroughInFlight++
	w.ThroughTask = c.TaskTracker().StartReqOut(c, msg, w.ParentTask)
	p.Send(msg)
}

func (m *pipeline) receiveThrough() bool {
	c := m.c
	if len(c.Ports.Through) == 0 {
		return false
	}
	progress := false
	for range c.Spec.NumReqPerCycle {
		msg, ok := c.Ports.Through[0].RetrieveIncoming()
		if !ok {
			break
		}
		m.receiveSector(msg) // A reset can leave late replies with no owner.
		progress = true
	}
	return progress
}

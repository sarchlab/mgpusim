package cp

import (
	"encoding/binary"

	"github.com/sarchlab/akita/v5/mem/memprotocol"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// The driver bounds submitted slots by the ring capacity. Only the first
// AQLPrefetch entries per queue can consume fetch bandwidth or buffer data.
// Both reads in flight and fetched packets survive checkpoint/restore.
type aqlQueue struct {
	ID, Published uint64
	Pending       []aqlEntry
}

type aqlEntry struct {
	Request    messaging.Msg
	Read, Task uint64
	Ready      bool
}

func (m *cpMiddleware) doorbell(msg messaging.Msg) bool {
	c := m.comp
	req := msg.Payload.(protocol.LaunchKernelReq)
	if c.Spec.AQLPrefetch == 0 || req.QueueID == 0 || req.PacketPA%kernels.DispatchPacketBytes != 0 {
		panic("cp: invalid AQL doorbell")
	}
	for i := range c.State.Queues {
		q := &c.State.Queues[i]
		if q.ID == req.QueueID {
			q.publish(msg, req.Doorbell)
			c.Ports.ToDriver.RetrieveIncoming()
			return true
		}
	}
	q := aqlQueue{ID: req.QueueID}
	q.publish(msg, req.Doorbell)
	c.State.Queues = append(c.State.Queues, q)
	c.Ports.ToDriver.RetrieveIncoming()
	return true
}

func (q *aqlQueue) publish(msg messaging.Msg, index uint64) {
	if index != q.Published+1 {
		panic("cp: AQL write index out of order")
	}
	q.Published = index
	q.Pending = append(q.Pending, aqlEntry{Request: msg})
}

func (m *cpMiddleware) stepQueues() bool {
	c := m.comp
	s := &c.State
	if len(s.Queues) == 0 {
		return false
	}
	port := c.Ports.ToQueue[0]
	progress := m.receivePacket(port)
	if port.CanSend() {
		progress = m.fetchPacket(port) || progress
	}
	// An ordered dispatch waits through the previous release on this
	// queue. An outstanding barrier does not stall other queues.
	for i := range s.Queues {
		index := (s.NextQueue + i) % len(s.Queues)
		q := &s.Queues[index]
		if len(q.Pending) == 0 || !q.Pending[0].Ready || m.queueRunning(q.ID) {
			continue
		}
		req := q.Pending[0].Request
		if s.Admission.ReqID != 0 && s.Admission.ReqID != req.ID {
			continue
		}
		progress = m.processLaunchKernelReq(req) || progress
		if s.Admission.ReqID == 0 && m.queueRunning(q.ID) {
			q.Pending[0] = aqlEntry{}
			q.Pending = q.Pending[1:]
			s.NextQueue = (index + 1) % len(s.Queues)
		}
		break
	}
	return progress
}

func (m *cpMiddleware) queueRunning(queue uint64) bool {
	for i := range m.comp.State.Dispatchers {
		d := &m.comp.State.Dispatchers[i]
		if d.IsDispatching && d.Dispatching.Payload.(protocol.LaunchKernelReq).QueueID == queue {
			return true
		}
	}
	return false
}

func (m *cpMiddleware) fetchPacket(port messaging.Port) bool {
	c := m.comp
	for i := range c.State.Queues {
		n := (c.State.NextFetch + i) % len(c.State.Queues)
		pending := c.State.Queues[n].Pending
		for j := range min(len(pending), c.Spec.AQLPrefetch) {
			e := &pending[j]
			if e.Read != 0 || e.Ready {
				continue
			}
			req := e.Request.Payload.(protocol.LaunchKernelReq)
			read := messaging.Msg{ID: c.NewID(), Src: port.AsRemote(), Dst: c.Spec.QueueMemory.Find(req.PacketPA),
				TrafficBytes: 12, Payload: memprotocol.ReadReq{Address: req.PacketPA, PID: req.PID,
					AccessByteSize: kernels.DispatchPacketBytes}}
			e.Read = read.ID
			e.Task = c.TaskTracker().StartReqOut(c, read, 0)
			port.Send(read)
			c.State.NextFetch = (n + 1) % len(c.State.Queues)
			return true
		}
	}
	return false
}

func (m *cpMiddleware) receivePacket(port messaging.Port) bool {
	rsp, ok := port.RetrieveIncoming()
	if !ok {
		return false
	}
	c := m.comp
	for i := range c.State.Queues {
		q := &c.State.Queues[i]
		for j := range min(len(q.Pending), c.Spec.AQLPrefetch) {
			e := &q.Pending[j]
			if e.Read == 0 || e.Read != rsp.RspTo {
				continue
			}
			req := e.Request.Payload.(protocol.LaunchKernelReq)
			data := rsp.Payload.(memprotocol.DataReadyRsp).Data
			if _, err := binary.Decode(data, binary.LittleEndian, &req.Packet); err != nil {
				panic(err)
			}
			if _, valid := req.Packet.ReleaseFence(); !valid || req.Packet.CompletionSignal != req.Doorbell {
				panic("cp: stale or invalid AQL slot")
			}
			e.Request.Payload = req
			c.TaskTracker().EndReqOut(e.Task)
			e.Read, e.Task, e.Ready = 0, 0, true
			return true
		}
	}
	panic("cp: unknown packet response")
}

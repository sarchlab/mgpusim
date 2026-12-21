package runtime

import "github.com/sarchlab/mgpusim/v5/amd/kernels"

// AQLSlots bounds the number of submitted and unretired launches per queue.
// The runtime can capture more commands, but only the driver publishes them.
func (r *Runtime) AQLSlots() int { return r.config.AQLSlots }

func (r *Runtime) ringSlot(q CommandQueue, index uint64) Ptr {
	queue := r.queue(q)
	if queue.Ring == 0 {
		size := r.AQLSlots() * kernels.DispatchPacketBytes
		if r.config.AQLHost {
			queue.Ring = r.AllocateHostBuffer(q, size).Address
		} else {
			queue.Ring = r.AllocateMemory(queue.Context, uint64(size))
		}
		// CP fetches bypass the CU caches. The ring stays private unless
		// a kernel is given the dispatch pointer (see PublishPacket).
		r.rangeOwner(r.QueuePID(q), uint64(queue.Ring), uint64(size)).QueueRing = true
	}
	return queue.Ring + Ptr((index-1)%uint64(r.AQLSlots())*kernels.DispatchPacketBytes)
}

// PublishPacket publishes one slot after the driver has secured a free
// credit. A device packet was written by a preceding timed upload. A host
// packet is a CPU store, like other WriteHost calls. Neither is overwritten
// until the driver receives the launch's completion signal.
func (r *Runtime) PublishPacket(q CommandQueue, cmd Command) {
	addr := cmd.PacketAddresses[0]
	if r.config.AQLHost {
		b := HostBuffer{Context: r.QueueContext(q), Address: addr, ByteSize: kernels.DispatchPacketBytes}
		if err := r.WriteHost(b, cmd.Packets[0].Packet); err != nil {
			panic(err)
		}
	}
	if cmd.Code.Meta.EnableSgprDispatchPtr {
		r.markRangeDirty(r.QueuePID(q), uint64(addr), kernels.DispatchPacketBytes)
	}
}

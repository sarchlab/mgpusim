package runtime

import (
	"slices"

	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

// AQLSlots bounds the number of submitted and unretired launches per queue.
// The runtime can capture more commands, but only the driver publishes them.
func (r *Runtime) AQLSlots() int { return r.config.AQLSlots }

func (r *Runtime) ringSlot(q CommandQueue, index uint64) Ptr {
	queue := r.queue(q)
	if queue.Ring == 0 {
		r.allocateRing(q, queue)
	}
	return queue.Ring + Ptr((index-1)%uint64(r.AQLSlots())*kernels.DispatchPacketBytes)
}

func (r *Runtime) allocateRing(q CommandQueue, queue *queueData) {
	ctx := r.context(queue.Context)
	size := uint64(r.AQLSlots()) * kernels.DispatchPacketBytes
	device := queue.GPU
	if r.config.AQLHost {
		device = 0
	}
	if r.shares(size, device) {
		queue.Ring = r.allocateSmall(ctx, device, size)
	} else {
		queue.Ring = r.allocateWhole(ctx, device, size)
	}
	b := r.rangeOwner(ctx.PID, uint64(queue.Ring), size)
	b.QueueRing = q
	if !r.config.AQLHost {
		// A reused frame may have cached data anywhere in the ring.
		queue.DirtySlots = make([]bool, r.AQLSlots())
		if b.Dirty {
			for i := range queue.DirtySlots {
				queue.DirtySlots[i] = true
			}
			b.Dirty = false
		}
	}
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
		return
	}
	if cmd.Code.Meta.EnableSgprDispatchPtr {
		r.exposePacket(r.queue(q), addr)
	}
}

// CP fetches bypass CU caches. A kernel reading its dispatch pointer can
// cache the adjacent packet too. On unusual platforms where virtual line
// boundaries need not match physical ones, conservatively cover the ring.
func (r *Runtime) exposePacket(queue *queueData, addr Ptr) {
	line := r.CacheLineBytes()
	if line == 0 {
		line = objectAlign
	}
	first, end := uint64(0), uint64(len(queue.DirtySlots))
	if line <= r.pageSize() && r.framesAreWholeLines(r.devices[queue.GPU], line) {
		width := max(1, line/kernels.DispatchPacketBytes)
		index := uint64(addr-queue.Ring) / kernels.DispatchPacketBytes
		first = index / width * width
		end = min(end, first+width)
	}
	for i := first; i < end; i++ {
		queue.DirtySlots[i] = true
	}
}

// Called only for a range that overlaps this ring.
func (q *queueData) dirtyPackets(addr Ptr, size uint64) bool {
	if len(q.DirtySlots) == 0 || size == 0 {
		return false
	}
	first := uint64(max(q.Ring, addr)-q.Ring) / kernels.DispatchPacketBytes
	last := (uint64(addr) + size - 1 - uint64(q.Ring)) / kernels.DispatchPacketBytes
	return slices.Contains(q.DirtySlots[first:min(last+1, uint64(len(q.DirtySlots)))], true)
}

// CompletePacketFlush records the driver's receipt of all range maintenance
// replies before an internal packet write. Clear only the packet covered by
// that flush. Smaller sectors of a neighboring packet may still be cached.
func (r *Runtime) CompletePacketFlush(q CommandQueue, cmd Command) {
	queue := r.queue(q)
	if !cmd.Internal || cmd.ByteSize != kernels.DispatchPacketBytes || cmd.Dst < queue.Ring {
		return
	}
	offset := uint64(cmd.Dst - queue.Ring)
	index := offset / kernels.DispatchPacketBytes
	if offset%kernels.DispatchPacketBytes == 0 && index < uint64(len(queue.DirtySlots)) {
		queue.DirtySlots[index] = false
	}
}

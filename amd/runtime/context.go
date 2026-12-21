package runtime

import "github.com/sarchlab/akita/v5/mem/vm"

// Context identifies a Runtime-owned address space and device selection.
type Context uint64

// CommandQueue identifies a Runtime-owned ordered stream.
type CommandQueue uint64

// CommandID identifies a submitted command.
type CommandID uint64

// Event identifies a zero-duration timestamp marker.
type Event uint64

type buffer struct {
	QueueRing CommandQueue
	Address   Ptr
	Size      uint64
	Dirty     bool
}

// overlaps reports whether the allocation has a byte of [addr, addr+size).
func (b *buffer) overlaps(addr, size uint64) bool {
	return uint64(b.Address) < addr+size && addr < uint64(b.Address)+b.Size
}

type contextData struct {
	PID     vm.PID
	GPU     int
	Buffers []buffer

	// PendingMetadata holds private launch allocations (code, kernargs and
	// packets) until their initializing DMA completes. Kernels cannot have
	// accessed those new virtual addresses.
	PendingMetadata map[Ptr]CommandID
}
type queueData struct {
	Ring       Ptr
	DirtySlots []bool
	NextPacket uint64
	Context    Context
	GPU        int
	Pending    []Command
	Unfinished uint64
}

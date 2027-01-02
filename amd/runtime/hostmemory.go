package runtime

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"reflect"
)

// HostBuffer describes CPU storage in a Runtime address space. It contains no
// Go memory pointer. Its owner controls lifetime and synchronization.
type HostBuffer struct {
	Context  Context
	Address  Ptr
	ByteSize int
}

// AllocateHostBuffer allocates CPU storage in the queue's address space
// without changing its context's selected GPU. A buffer smaller than a page
// shares a CPU page with the other small host buffers of the address space,
// as AllocateMemory packs small allocations; a larger one takes whole pages.
func (r *Runtime) AllocateHostBuffer(q CommandQueue, size int) HostBuffer {
	if size < 0 {
		panic("runtime: host buffer cannot have negative size")
	}
	h := r.queue(q).Context
	if size == 0 {
		return HostBuffer{Context: h}
	}
	ctx := r.context(h)
	var ptr Ptr
	if r.shares(uint64(size), 0) {
		ptr = r.allocateSmall(ctx, 0, uint64(size))
	} else {
		ptr = r.allocateWhole(ctx, 0, uint64(size))
	}
	return HostBuffer{Context: h, Address: ptr, ByteSize: size}
}

// WriteHost encodes Go values into CPU storage without advancing time. The
// caller must not overwrite a source still used by submitted work.
func (r *Runtime) WriteHost(b HostBuffer, src any) error {
	size := binary.Size(src)
	if size < 0 {
		return fmt.Errorf("runtime: cannot encode %T into a host buffer", src)
	}
	if size != b.ByteSize {
		return fmt.Errorf("runtime: host buffer size mismatch")
	}
	// Encode a slice in parts, so that a large array needs no full copy here.
	v := reflect.ValueOf(src)
	if v.Kind() != reflect.Slice || v.Len() <= hostWritePart {
		return r.encodeHost(b, src)
	}
	stride := size / v.Len()
	for start := 0; start < v.Len(); start += hostWritePart {
		end := min(start+hostWritePart, v.Len())
		part := HostBuffer{Context: b.Context, Address: b.Address + Ptr(start*stride), ByteSize: (end - start) * stride}
		if err := r.encodeHost(part, v.Slice(start, end).Interface()); err != nil {
			return err
		}
	}
	return nil
}

// hostWritePart is the most elements of a slice that WriteHost encodes at once.
const hostWritePart = 1 << 16

func (r *Runtime) encodeHost(b HostBuffer, src any) error {
	data := make([]byte, b.ByteSize)
	if _, err := binary.Encode(data, binary.LittleEndian, src); err != nil {
		return err
	}
	r.writeBytes(b.Context, b.Address, data)
	return nil
}

// ReadHost decodes CPU storage without advancing time. It does not wait for a
// submitted copy, consume the buffer, or check whether work still uses it.
func (r *Runtime) ReadHost(b HostBuffer, dst any) error {
	if binary.Size(dst) != b.ByteSize {
		return fmt.Errorf("runtime: host buffer size mismatch")
	}
	return binary.Read(bytes.NewReader(r.readBytes(b.Context, b.Address, uint64(b.ByteSize))), binary.LittleEndian, dst)
}
func (r *Runtime) readBytes(h Context, addr Ptr, size uint64) []byte {
	out := make([]byte, size)
	r.storagePages(h, addr, size, func(offset, paddr, n uint64) { copy(out[offset:offset+n], r.storage.Read(paddr, n)) })
	return out
}
func (r *Runtime) writeBytes(h Context, addr Ptr, data []byte) {
	r.storagePages(h, addr, uint64(len(data)), func(offset, paddr, n uint64) {
		r.storage.Write(paddr, data[offset:offset+n])
	})
}
func (r *Runtime) storagePages(h Context, addr Ptr, size uint64, visit func(uint64, uint64, uint64)) {
	pid := r.context(h).PID
	for offset := uint64(0); offset < size; {
		page, ok := r.pageTable.Find(pid, uint64(addr)+offset)
		if !ok {
			panic("runtime: storage page not found")
		}
		inPage := uint64(addr) + offset - page.VAddr
		n := min(page.PageSize-inPage, size-offset)
		visit(offset, page.PAddr+inPage, n)
		offset += n
	}
}

// stageUpload is only for Runtime-owned code/dispatch snapshots. Ordinary H2D
// submissions take addresses and never snapshot caller data.
func (r *Runtime) stageUpload(q CommandQueue, dst Ptr, data any) CommandID {
	b := r.AllocateHostBuffer(q, binary.Size(data))
	if err := r.WriteHost(b, data); err != nil {
		panic(err)
	}
	return r.stageHostBuffer(q, dst, b)
}

// stageHostBuffer queues the copy of a host buffer that the runtime filled
// into a Runtime-owned allocation. The copy owns the buffer and releases it
// when it completes.
func (r *Runtime) stageHostBuffer(q CommandQueue, dst Ptr, b HostBuffer) CommandID {
	cmd := Command{Kind: CopyH2D, Src: b.Address, Dst: dst, ByteSize: b.ByteSize, Internal: true}
	if b.Address != 0 {
		cmd.Owned = []Ptr{b.Address}
	}
	return r.enqueue(q, cmd)
}

// AllocateZeroedBuffer reserves scratch storage in the queue's address
// space. Recycled GPU pages may still have cached lines. Initialize them
// with a coherent upload ordered before subsequent work on this queue.
// The caller owns the returned address until FreeMemory.
func (r *Runtime) AllocateZeroedBuffer(q CommandQueue, size int, host bool) Ptr {
	if size <= 0 {
		panic("runtime: expected positive buffer size")
	}
	ctx := r.QueueContext(q)
	if host {
		ptr := r.AllocateHostBuffer(q, size).Address
		r.clearBuffer(ctx, ptr, uint64(size))
		return ptr
	}
	device := r.queue(q).GPU
	if device > r.GetNumGPUs() {
		panic("runtime: scratch storage requires a physical GPU")
	}
	c := r.context(ctx)
	gpu := c.GPU
	c.GPU = device
	defer func() { c.GPU = gpu }()
	ptr := r.AllocateMemory(ctx, uint64(size))
	if r.NeedsFlush(ctx, ptr, uint64(size)) {
		staging := r.AllocateHostBuffer(q, size)
		r.clearBuffer(ctx, staging.Address, uint64(size))
		r.recordFirstUpload(q, ptr, r.stageHostBuffer(q, ptr, staging))
	} else {
		r.clearBuffer(ctx, ptr, uint64(size))
	}
	return ptr
}

func (r *Runtime) clearBuffer(ctx Context, address Ptr, size uint64) {
	zero := make([]byte, min(size, r.pageSize()))
	r.storagePages(ctx, address, size, func(_, paddr, n uint64) {
		r.storage.Write(paddr, zero[:n])
	})
}

// InspectMemory visits the backing memory page by page without simulating
// a transfer. Only inspect published writes after the appropriate fence.
// This operation neither waits for producers nor snoops dirty cache lines.
func (r *Runtime) InspectMemory(ctx Context, address Ptr, size uint64, visit func(offset uint64, page []byte)) {
	r.storagePages(ctx, address, size, func(offset, paddr, n uint64) {
		visit(offset, r.storage.Read(paddr, n))
	})
}

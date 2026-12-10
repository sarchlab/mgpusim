package runtime

import (
	_ "embed"
	"math"
	"sync"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/runtime/internal"
)

//go:embed memcopy.hsaco
var kernelBytes []byte

// EnqueueMemCopyD2D uses the device copy kernel on this stream.
func (r *Runtime) EnqueueMemCopyD2D(q CommandQueue, dst, src Ptr, size int) CommandID {
	co := insts.LoadKernelCodeObjectFromBytes(kernelBytes, "copyKernel")
	if co == nil {
		panic("fail to load copyKernel")
	}
	args := KernelMemCopyArgs{src, dst, int64(size)}
	return r.EnqueueLaunchKernel(q, co, [3]uint32{uint32((size + 3) / 4), 1, 1}, [3]uint16{64, 1, 1}, &args)
}

//go:embed kernels/host_copy.hsaco
var hostCopyCode []byte

// The two embedded code objects are immutable. Only each dispatch packet
// and its argument storage belong to an individual copy.
var (
	byteCopyKernel   = loadCopyKernel("host_copy_1")
	vectorCopyKernel = loadCopyKernel("host_copy_16")
)

func loadCopyKernel(name string) func() *insts.KernelCodeObject {
	return sync.OnceValue(func() *insts.KernelCodeObject {
		co := insts.LoadKernelCodeObjectFromBytes(hostCopyCode, name)
		if co == nil {
			panic("runtime: missing host copy kernel " + name)
		}
		return co
	})
}

// enqueueHostCopy prepares a dispatch on the submitting stream, retaining the
// copy command's identity and ownership. Its code, kernarg and AQL uploads go
// through stageHostBuffer, which queues descriptors directly, without recursion.
func (r *Runtime) enqueueHostCopy(q CommandQueue, cmd Command) CommandID {
	if r.canDispatchCopy(q, cmd) {
		kernel, items := byteCopyKernel, cmd.ByteSize
		if cmd.Src%16 == 0 && cmd.Dst%16 == 0 && cmd.ByteSize%16 == 0 {
			kernel, items = vectorCopyKernel, cmd.ByteSize/16
		}
		args := struct{ Src, Dst Ptr }{cmd.Src, cmd.Dst}
		cmd = r.prepareDispatch(q, cmd, kernel(), [3]uint32{uint32(items), 1, 1}, [3]uint16{512, 1, 1}, &args,
			dispatchOptions{})
	}
	return r.enqueue(q, cmd)
}

// Check the current placement before paying for code, arguments or a packet.
// The driver checks it again at execution, as a queued page may have migrated.
func (r *Runtime) canDispatchCopy(q CommandQueue, cmd Command) bool {
	if cmd.ByteSize <= 0 || uint64(cmd.ByteSize) > min(r.config.HostCopyKernelMaxBytes, math.MaxUint32) {
		return false
	}
	gpu := r.queue(q).GPU
	if r.devices[gpu].Type != internal.DeviceTypeGPU {
		return false
	}
	addr := uint64(cmd.Dst)
	if cmd.Kind == CopyD2H {
		addr = uint64(cmd.Src)
	}
	pid := r.QueuePID(q)
	for remaining := uint64(cmd.ByteSize); remaining > 0; {
		page, ok := r.pageTable.Find(pid, addr)
		if !ok || r.DeviceIDByPAddr(page.PAddr) != gpu {
			return false
		}
		n := min(remaining, page.PageSize-(addr-page.VAddr))
		remaining -= n
		addr += n
	}
	return true
}

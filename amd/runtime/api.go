package runtime

import (
	_ "embed"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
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

// enqueueHostCopy prepares a dispatch on the submitting stream, retaining the
// copy command's identity and ownership. Its code, kernarg and AQL uploads go
// through stageHostBuffer, which queues descriptors directly, without recursion.
func (r *Runtime) enqueueHostCopy(q CommandQueue, cmd Command) CommandID {
	if cmd.ByteSize > 0 && uint64(cmd.ByteSize) <= r.config.HostCopyKernelMaxBytes {
		name, items := "host_copy_1", cmd.ByteSize
		if cmd.Src%16 == 0 && cmd.Dst%16 == 0 && cmd.ByteSize%16 == 0 {
			name, items = "host_copy_16", cmd.ByteSize/16
		}
		co := insts.LoadKernelCodeObjectFromBytes(hostCopyCode, name)
		args := struct{ Src, Dst Ptr }{cmd.Src, cmd.Dst}
		cmd = r.prepareDispatch(q, cmd, co, [3]uint32{uint32(items), 1, 1}, [3]uint16{512, 1, 1}, &args)
	}
	return r.enqueue(q, cmd)
}

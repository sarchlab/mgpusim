package protocol

import (
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
)

// FlushReq writes back the physical byte range before a host transfer.
// A read keeps the clean lines. Zero length is the legacy full flush.
type FlushReq struct {
	Address, ByteSize uint64
	ReadOnly          bool
}

// A LaunchKernelReq asks a GPU to launch an already-uploaded kernel.
// Executable bytes live at Packet.KernelObject in the PID address space; only
// launch metadata crosses the driver boundary.
type LaunchKernelReq struct {
	// A nonzero Doorbell announces a visible AQL slot. Packet is left
	// empty until the command processor fetches the slot at PacketPA.
	Doorbell, PacketPA uint64
	QueueID            uint64 // Stable runtime stream identity for XCD queue placement.
	YoungerQueues      int    // Number of newer streams on this process and device.
	InternalCopy       bool   // Driver dispatch, excluded from application kernel timing.
	LaunchID           int    // One-based application launch across queues. Zero for internal work.
	TrailingRelease    bool   // Request a release after the dispatch without changing its AQL packet.
	PID                vm.PID

	Packet        kernels.HsaKernelDispatchPacket
	Preload       kernels.KernargPreload
	PacketAddress uint64
	CodeObject    insts.CodeObjectMetadata
	Selection     kernels.WGSelection

	// CodeRanges are the physical byte ranges that hold the kernel's code
	// image, one for each run of physically contiguous pages. Pages that are
	// not mapped are left out.
	CodeRanges []memcontrolprotocol.AddressRange
}

// LaunchKernelRsp is the response that is sent by the GPU to the driver when
// the kernel completes execution. The original LaunchKernelReq is identified
// by Msg.RspTo.
type LaunchKernelRsp struct {
}

// HostCopyDirection is the direction of a copy between the host and a GPU.
type HostCopyDirection string

const (
	HostToDevice HostCopyDirection = "host-to-device"
	DeviceToHost HostCopyDirection = "device-to-host"
)

// HostCopyReq asks a command processor to copy ByteSize bytes between host
// memory and the memory below the L2 of its GPU with a data mover. Both
// addresses are physical and may have any byte alignment. The range must be
// non-empty and stay within one page on each side. The GPU answers with a
// GeneralRsp when the last byte has been written.
type HostCopyReq struct {
	Direction     HostCopyDirection
	HostAddress   uint64
	DeviceAddress uint64
	ByteSize      uint64
}

// HostCopyReqBytes is the fixed size of a HostCopyReq on the network: a 12 B
// request header, two 8 B addresses, and a 4 B length. It carries no data.
const HostCopyReqBytes = 32

// A MemCopyH2DReq is a request that asks the DMAEngine to copy memory from
// the host to the device.
//
// Deprecated: the Driver and the command processors use HostCopyReq. Only the
// retained amd/timing/dma engine still handles this message.
type MemCopyH2DReq struct {
	SrcBuffer  []byte
	DstAddress uint64
}

// A MemCopyD2HReq is a request that asks the DMAEngine to copy memory from
// the device to the host.
//
// Deprecated: the Driver and the command processors use HostCopyReq. Only the
// retained amd/timing/dma engine still handles this message.
type MemCopyD2HReq struct {
	SrcAddress uint64
	ByteSize   uint64
	DstOffset  uint64
}

// RDMADrainCmdFromDriver is the driver asking CP to drain the local RDMA.
type RDMADrainCmdFromDriver struct {
}

// RDMADrainRspToDriver is a rsp to driver indicating completion of RDMA
// drain.
type RDMADrainRspToDriver struct {
}

// RDMARestartCmdFromDriver is a cmd to unpause the RDMA.
type RDMARestartCmdFromDriver struct {
}

// RDMARestartRspToDriver indicates the RDMA restart is complete.
type RDMARestartRspToDriver struct {
}

// GeneralRsp is a generic acknowledgement that a request has completed. The
// request being acknowledged is identified by Msg.RspTo. It replaces
// Akita v4's sim.GeneralRsp.
type GeneralRsp struct {
}

// MemCopyD2HRsp returns copied bytes to the host driver. The request's destination
// offset is host bookkeeping; the GPU never mutates a caller-owned buffer.
//
// Deprecated: a device-to-host HostCopyReq writes host memory and is answered
// with a GeneralRsp. Only the retained amd/timing/dma engine still sends this
// message.
type MemCopyD2HRsp struct{ Data []byte }

// The page-migration commands of the driver. Every command names one page of
// the system page size and has a fixed size. A command processor works on
// the commands of different pages at the same time and answers each one with
// a GeneralRsp when its own work is done.

// PageHoldReq asks a command processor to hold the page at VAddr of process
// PID in every address translator of its GPU (memcontrolprotocol.CmdHold).
// The answer follows the last acknowledgement: no access of the GPU to the
// page is outstanding and no translation of it is in flight.
type PageHoldReq struct {
	PID      vm.PID
	VAddr    uint64
	PageSize uint64
}

// PageReleaseReq asks a command processor to release the page at VAddr of
// process PID in every address translator of its GPU
// (memcontrolprotocol.CmdRelease). The answer follows the last
// acknowledgement.
type PageReleaseReq struct {
	PID      vm.PID
	VAddr    uint64
	PageSize uint64
}

// PageShootdownReq asks a command processor to drop the translation of the
// page at VAddr of process PID from every TLB of its GPU.
type PageShootdownReq struct {
	PID      vm.PID
	VAddr    uint64
	PageSize uint64
}

// PageFlushReq asks the command processor of the GPU that a page leaves to
// write the dirty L2 lines of the frame at PAddr back and then drop the
// lines of the frame: on every L2 bank, a Flush of the frame, and, after its
// acknowledgement, an Invalidate. The answer follows the last
// acknowledgement, so the memory below the L2 holds the page.
type PageFlushReq struct {
	PAddr    uint64
	PageSize uint64
}

// PageInvalidateReq asks a command processor to drop the L2 lines of the
// frame at PAddr without writing them back. The driver sends it for the
// frame that a page moves to, which may have been used before, and waits
// for the answer before the page is copied: a line of the frame that the
// L2 was already writing back has then reached the memory below it.
type PageInvalidateReq struct {
	PAddr    uint64
	PageSize uint64
}

// PageCopyReq asks the command processor of the GPU that a page moves to to
// pull the page with its data mover: from SrcAddress, in the memory below
// the L2 of another GPU, to DstAddress, in the memory below its own L2. A
// command processor passes the requests to the data mover in the order they
// arrive.
type PageCopyReq struct {
	SrcAddress uint64
	DstAddress uint64
	PageSize   uint64
}

// AccessCounterNotification tells the driver that the remote accesses of GPU
// DeviceID to the physical page frame at PAddr reached the threshold of its
// RDMA engine (sarchlab/akita#590). The driver does not answer.
type AccessCounterNotification struct {
	PAddr    uint64
	DeviceID uint64
}

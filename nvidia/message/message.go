package message

import (
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/nvidia/trace"
)

// DriverToDeviceMsg asks a GPU to run a kernel.
type DriverToDeviceMsg struct {
	Kernel uint64
}

// DeviceToDriverMsg reports that a GPU has finished a kernel.
type DeviceToDriverMsg struct {
	KernelFinished bool
	DeviceID       string
}

// DeviceToSMMsg dispatches a thread block to an SM.
type DeviceToSMMsg struct {
	Threadblock trace.BlockRef
}

// SMToDeviceMsg reports that an SM has finished a thread block.
type SMToDeviceMsg struct {
	NumThreadFinished uint64
	SMID              string
}

// SMToSMSPMsg dispatches warps to an SM sub-partition, or, with
// ReleaseBarrier, tells it that every warp of Block has reached the barrier.
type SMToSMSPMsg struct {
	WarpList       []trace.WarpRef
	ReleaseBarrier bool
	Block          trace.BlockRef
}

// SMSPToSMMsg reports that an SM sub-partition has finished a warp, or, with
// BarrierArrive, that the warp has reached a BAR.SYNC.
type SMSPToSMMsg struct {
	WarpFinished  bool
	BarrierArrive bool
	Warp          trace.WarpRef
	SMSPID        string
}

// Protocol registers the values carried by each controller boundary.
var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{Name: "driver", Sends: []any{DriverToDeviceMsg{}}},
	messaging.RoleDef{Name: "device", Sends: []any{DeviceToDriverMsg{}, DeviceToSMMsg{}}},
	messaging.RoleDef{Name: "sm", Sends: []any{SMToDeviceMsg{}, SMToSMSPMsg{}}},
	messaging.RoleDef{Name: "smsp", Sends: []any{SMSPToSMMsg{}}},
)

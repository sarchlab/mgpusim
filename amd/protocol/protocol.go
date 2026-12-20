package protocol

import "github.com/sarchlab/akita/v5/sim/messaging"

// Protocol registers AMD GPU control and work-dispatch payloads for checkpoints.
var Protocol = messaging.DefineProtocol(
	messaging.RoleDef{
		Name: "driver",
		Sends: []any{
			FlushReq{},
			LaunchKernelReq{},
			HostCopyReq{},
			RDMADrainCmdFromDriver{},
			RDMARestartCmdFromDriver{},
			PageHoldReq{},
			PageReleaseReq{},
			PageShootdownReq{},
			PageFlushReq{},
			PageInvalidateReq{},
			PageCopyReq{},
		},
	},
	messaging.RoleDef{
		Name: "cp",
		Sends: []any{
			LaunchKernelRsp{},
			GeneralRsp{},
			RDMADrainRspToDriver{},
			RDMARestartRspToDriver{},
			MapWGReq{}, XCDLaunch{},
		},
	},
	messaging.RoleDef{
		Name: "legacydmahost", Sends: []any{
			MemCopyH2DReq{},
			MemCopyD2HReq{},
		},
	},
	messaging.RoleDef{Name: "hws", Sends: []any{XCDDone{}}},
	messaging.RoleDef{Name: "cu", Sends: []any{WGCompletionMsg{}}},
	messaging.RoleDef{Name: "accesscounter", Sends: []any{AccessCounterNotification{}}},
	messaging.RoleDef{Name: "dma", Sends: []any{GeneralRsp{}, MemCopyD2HRsp{}}},
)

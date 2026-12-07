package sample

import (
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/mgpusim/v5/amd/driver"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
)

const (
	launchKernelCommand = "*driver.LaunchKernelCommand"
	launchKernelRequest = "LaunchKernelReq"
)

// Explicit detailed reports and traces need their usual complete task stream.
// The dispatch table consumes the same CP handling interval as the timing path.
func timingTaskSelection() tasks.Selection {
	if !*kernelOnlyTracing || *visTracing || *memTracing || *isaDebug ||
		*reportAll || *instCountReportFlag || *reportCPIStackFlag ||
		*cacheLatencyReportFlag || *cacheHitRateReportFlag || *tlbHitRateReportFlag ||
		*rdmaTransactionCountReportFlag || *dramTransactionCountReportFlag || *simdBusyTimeTracerFlag {
		return tasks.Selection{}
	}
	return tasks.Selection{PortBuffer: kernelTimingBuffer, Start: kernelTimingTask}
}

// The per-GPU busy time includes time spent waiting at the CP before admission.
// Dispatch rows, by contrast, begin only when the CP starts handling the launch.
func kernelTimingBuffer(port messaging.Port, msg messaging.Msg, incoming bool) bool {
	if _, launch := msg.Payload.(protocol.LaunchKernelReq); !incoming || !launch {
		return false
	}
	_, processor := port.Owner().(*cp.Comp)
	return processor
}

func kernelTimingTask(owner tasks.Owner, info tasks.StartInfo) bool {
	switch info.Kind {
	case "Driver Command":
		_, driverOwner := owner.(*driver.Comp)
		return driverOwner && info.What == launchKernelCommand
	case tasks.KindReqIn:
		if *reportWorkgroupPlacement && info.What == "MapWGReq" {
			_, computeUnit := owner.(*cu.Comp)
			return computeUnit
		}
		_, processor := owner.(*cp.Comp)
		return processor && info.What == launchKernelRequest
	case tasks.KindIncomingBuffer:
		// kernelTimingBuffer already selected the CP's incoming launches.
		return info.What == launchKernelRequest
	default:
		return false
	}
}

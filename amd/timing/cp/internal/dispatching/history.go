package dispatching

import (
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// XCDTiming controls retention of the last slot on each dispatch pipe.
// A zero pipe count disables history. The HWS owns the delay profiles.
type XCDTiming struct {
	Pipes      int                   `json:"pipes"`
	GlobalIdle timing.VTimeInPicoSec `json:"global_idle_ps"`
	LocalIdle  timing.VTimeInPicoSec `json:"local_idle_ps"`
}

type pipeSlot struct {
	PID   vm.PID
	Queue uint64
	Rank  int
}

type activity struct {
	Active int
	Last   timing.VTimeInPicoSec
}

func (a activity) warm(now, limit timing.VTimeInPicoSec) bool {
	return a.Active > 0 || (a.Last != 0 && now-a.Last < limit)
}

// XCDHistory is shared by all dispatchers on a CP. Their partition
// responses may be interleaved or delivered out of timestamp order.
type XCDHistory struct {
	Pipes []pipeSlot
	Dies  []activity
}

func (h *XCDHistory) begin(cfg XCDTiming, now timing.VTimeInPicoSec,
	req protocol.LaunchKernelReq, rank, first, dies, groups int,
) []protocol.XCDStartup {
	if groups == 0 {
		return nil
	}
	if h.Dies == nil {
		h.Dies = make([]activity, dies)
		h.Pipes = make([]pipeSlot, cfg.Pipes)
	}
	var global activity
	for _, a := range h.Dies {
		global.Active += a.Active
		global.Last = max(global.Last, a.Last)
	}
	if !global.warm(now, cfg.GlobalIdle) {
		clear(h.Pipes)
	}
	// The rank predicts timing only. QueueID still chooses the HWS
	// scheduling slot and preserves its existing CU rotation.
	pipe := rank % cfg.Pipes
	prior := h.Pipes[pipe]
	next := pipeSlot{req.PID, req.QueueID, rank}
	h.Pipes[pipe] = next

	starts := make([]protocol.XCDStartup, dies)
	for stripe := range min(dies, groups) {
		die := (first + stripe) % dies
		local := &h.Dies[die]
		starts[stripe] = protocol.XCDCold
		if prior.Queue != 0 && req.QueueID != 0 {
			switch {
			case prior != next:
				starts[stripe] = protocol.XCDSwitch
			case die != 0 && local.Active == 0 && local.Last == 0:
				// Without a prior completion we cannot establish an idle interval.
				starts[stripe] = protocol.XCDCold
			case die != 0 && !local.warm(now, cfg.LocalIdle):
				starts[stripe] = protocol.XCDWake
			default:
				starts[stripe] = protocol.XCDReuse
			}
		}
		local.Active++
	}
	return starts
}

func (h *XCDHistory) retire(die int, last timing.VTimeInPicoSec) {
	a := &h.Dies[die]
	a.Active--
	a.Last = max(a.Last, last)
}

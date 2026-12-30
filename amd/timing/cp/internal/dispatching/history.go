package dispatching

import (
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// XCDTiming controls retention of the last slot on each dispatch pipe.
// A zero pipe count disables history. The HWS owns the delay profiles.
type XCDTiming struct {
	Pipes      int                     `json:"pipes"`
	GlobalIdle timing.VTimeInPicoSec   `json:"global_idle_ps"`
	LocalIdle  timing.VTimeInPicoSec   `json:"local_idle_ps"`
	Exit       []timing.VTimeInPicoSec `json:"exit_ps"`
}

func (cfg XCDTiming) exitDuration(die int) timing.VTimeInPicoSec {
	if len(cfg.Exit) == 0 {
		return 0
	}
	return cfg.Exit[die]
}

type pipeSlot struct {
	PID   vm.PID
	Queue uint64
	Rank  int
}

type activity struct {
	Active    int
	Last      timing.VTimeInPicoSec
	Pipes     []pipeSlot
	ExitUntil timing.VTimeInPicoSec
}

// xcdStart is frozen at admission, before individual links can stall.
type xcdStart struct {
	Mode      protocol.XCDStartup
	NotBefore timing.VTimeInPicoSec
}

// admit evaluates expiry lazily. New arrivals can reserve a slot during
// exit, but every such reservation inherits the same absolute deadline.
func (a *activity) admit(now, limit, exit timing.VTimeInPicoSec,
	pipe int, next pipeSlot, globalHit bool,
) xcdStart {
	expired := a.Active == 0 && a.Last != 0 && now >= a.Last+limit
	if expired {
		clear(a.Pipes)
		a.ExitUntil = a.Last + limit + exit
	}
	if now >= a.ExitUntil {
		a.ExitUntil = 0
	}
	prior := a.Pipes[pipe]
	a.Pipes[pipe] = next
	mode := protocol.XCDCold
	switch {
	case expired && globalHit:
		mode = protocol.XCDWake
	case next.Queue == 0 || prior.Queue == 0:
	case prior == next:
		mode = protocol.XCDReuse
	default:
		mode = protocol.XCDSwitch
	}
	return xcdStart{Mode: mode, NotBefore: a.ExitUntil}
}

// XCDHistory is shared by all dispatchers on a CP. XCD 0 sees every
// dispatch, even when it has no work-group of its own. Other XCDs see
// only their local partitions.
type XCDHistory struct {
	Global activity
	Dies   []activity
}

func (h *XCDHistory) begin(cfg XCDTiming, now timing.VTimeInPicoSec,
	req protocol.LaunchKernelReq, rank, first, dies, groups int,
) []xcdStart {
	if groups == 0 {
		return nil
	}
	if h.Dies == nil {
		h.Dies = make([]activity, dies)
		h.Global.Pipes = make([]pipeSlot, cfg.Pipes)
		for i := 1; i < dies; i++ {
			h.Dies[i].Pipes = make([]pipeSlot, cfg.Pipes)
		}
	}
	// The rank predicts timing only. QueueID still chooses the HWS
	// scheduling slot and preserves its existing CU rotation.
	pipe := rank % cfg.Pipes
	next := pipeSlot{req.PID, req.QueueID, rank}
	global := h.Global.admit(now, cfg.GlobalIdle, cfg.exitDuration(0), pipe, next, false)
	starts := make([]xcdStart, dies)
	for stripe := range min(dies, groups) {
		die := (first + stripe) % dies
		local := &h.Dies[die]
		starts[stripe] = global
		if die != 0 {
			starts[stripe] = local.admit(now, cfg.LocalIdle, cfg.exitDuration(die), pipe, next, global.Mode == protocol.XCDReuse)
		}
		local.Active++
		h.Global.Active++
	}
	return starts
}

func (h *XCDHistory) retire(die int, last timing.VTimeInPicoSec) {
	a := &h.Dies[die]
	a.Active--
	a.Last = max(a.Last, last)
	h.Global.Active--
	h.Global.Last = max(h.Global.Last, last)
}

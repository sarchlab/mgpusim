package dispatching

import (
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
)

// FetchHistory keeps only the last mapping on this dispatcher. Any different
// mapping, including an intervening runtime copy kernel, evicts its tags.
// Every work-group in a launch sees the same Warm snapshot, even across CUs.
// Touched collects new tags for the next launch of the same mapping.
type FetchHistory struct {
	PID                 vm.PID
	Object, Offset, End uint64
	Warm, Touched       protocol.InstructionWindows
	Invalidated         bool
}

func (h *FetchHistory) begin(k protocol.LaunchKernelReq) {
	meta := k.CodeObject.Meta
	if h.PID != k.PID || h.Object != k.Packet.KernelObject ||
		h.Offset != meta.ImageOffset || h.End != meta.ImageEnd || h.Invalidated {
		*h = FetchHistory{PID: k.PID, Object: k.Packet.KernelObject, Offset: meta.ImageOffset, End: meta.ImageEnd}
	}
}

func (h *FetchHistory) record(w protocol.InstructionWindows) {
	if !h.Invalidated {
		h.Touched.Include(w)
	}
}

func (h *FetchHistory) complete() {
	// A slice already sent to a component must not be changed.
	if len(h.Touched) > 0 {
		h.Touched.Include(h.Warm)
		h.Warm, h.Touched = h.Touched, nil
	}
}

// Invalidate keeps late responses for an old mapping out of the next launch.
func (h *FetchHistory) Invalidate(req protocol.PageShootdownReq) {
	if h.PID != req.PID || h.End <= h.Offset || req.PageSize == 0 {
		return
	}
	base := h.Object - min(h.Offset, h.Object)
	// Overflow-safe disjointness check using the original PT_LOAD extent.
	if req.VAddr < base {
		if base-req.VAddr >= req.PageSize {
			return
		}
	} else if req.VAddr >= h.Object && req.VAddr-h.Object >= h.End-h.Offset {
		return
	}
	// Direct work-groups and delayed XCD submissions must still see the
	// snapshot sent to earlier XCDs. The next begin discards it.
	h.Invalidated = true
	h.Touched = nil
}

package cu

import (
	"slices"

	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/wavefront"
)

// InstructionTranslationSpec is a delay experiment on block fetch. PageBits
// is the existing backing page size in log2 bytes. Zero disables the probe.
// The costs are incremental, in CU cycles, over the real fetch path.
type InstructionTranslationSpec struct {
	// OnlyPartialWindows charges the cold-window term only when the
	// aligned 32 KiB range is not fully backed by the image.
	OnlyPartialWindows bool   `json:"only_partial_windows"`
	PageBits           uint64 `json:"page_bits"`
	RegionCycles       int    `json:"region_cycles"`
	WindowCycles       int    `json:"window_cycles"`
}

const (
	codePage   = uint64(4096)
	codeWindow = 8 * codePage
)

// The fine state is local to this work-group. Its waves share outstanding
// lookups. Only the coarser timing tags can survive dispatch completion.
// Never cache an actual translation here: the real AT, TLB, L1I, fills and
// response path still handle every request, including their control messages.
type instructionTranslation struct {
	Base, End   uint64
	Regions     map[uint64]timing.VTimeInPicoSec
	Native      []uint64
	Touched     protocol.InstructionWindows
	WindowReady map[uint64]timing.VTimeInPicoSec
}

func (t *instructionTranslation) configure(object, offset, end uint64) bool {
	if end <= offset || end+codePage-1 < end {
		return false
	}
	// The runtime places a selected symbol, not every byte before it.
	// In a large image its original ELF offset can exceed the selected
	// symbol's VA. Clip the unused prefix at zero, retaining the actual
	// address and alignment for all fetched blocks.
	size := (end + codePage - 1) &^ (codePage - 1)
	remaining := size - offset
	if object%codePage != offset%codePage || object+remaining < object {
		return false
	}
	t.Base, t.End = object-min(offset, object), object+remaining
	t.Regions = make(map[uint64]timing.VTimeInPicoSec)
	t.WindowReady = make(map[uint64]timing.VTimeInPicoSec)
	return true
}

// An effective region must be aligned and wholly inside the mapped image.
// A pair of pages does not share a fine tag in this model.
func (t *instructionTranslation) region(addr uint64) uint64 {
	for _, n := range [...]uint64{16 * codePage, 8 * codePage, 4 * codePage} {
		start := addr &^ (n - 1)
		if start >= t.Base && n <= t.End-start {
			return start
		}
	}
	return addr &^ (codePage - 1)
}

// start is called only on the first required block in a region. Distinct
// regions in a pending window overlap the same initial service. The first
// reference to each native page uses the native translation path alone.
func (t *instructionTranslation) start(region, addr uint64, spec InstructionTranslationSpec,
	warm protocol.InstructionWindows, freq timing.Freq, now timing.VTimeInPicoSec,
) timing.VTimeInPicoSec {
	native := addr >> spec.PageBits
	win := addr &^ (codeWindow - 1)
	ready := now
	if !slices.Contains(t.Native, native) {
		t.Native = append(t.Native, native)
	} else {
		complete := win >= t.Base && codeWindow <= t.End-win
		if (!spec.OnlyPartialWindows || !complete) && !slices.Contains(warm, win) {
			until, exists := t.WindowReady[win]
			if !exists {
				until = freq.NCyclesLater(spec.WindowCycles, now)
				t.WindowReady[win] = until
			}
			ready = max(ready, until)
		}
		ready = freq.NCyclesLater(spec.RegionCycles, ready)
	}
	t.Regions[region] = ready
	t.Touched.Include(protocol.InstructionWindows{win})
	if _, ok := t.WindowReady[win]; !ok {
		t.WindowReady[win] = now
	}
	return ready
}

// A request that could have read ahead may begin the timing lookup while
// the buffered instructions issue. A redirect cancels its head start. Only
// the stream that actually needs these bytes can populate a timing tag.
type regionCandidate struct {
	Address, Epoch uint64
	Since          timing.VTimeInPicoSec
	Valid          bool
}

func (r *regionCandidate) start(addr, epoch uint64, now timing.VTimeInPicoSec) timing.VTimeInPicoSec {
	if !r.Valid || r.Epoch != epoch || r.Address != addr {
		*r = regionCandidate{Address: addr, Epoch: epoch, Since: now, Valid: true}
	}
	return r.Since
}

func (s *SchedulerImpl) translationReady(wf *Wavefront) bool {
	g := wf.group().state()
	t := &g.InstructionTranslation
	if t.Regions == nil {
		meta := g.Raw.CodeObject.Meta
		if !t.configure(wf.packet().KernelObject, meta.ImageOffset, meta.ImageEnd) {
			return true
		}
	}
	addr := s.nextBlockPC(wf)
	if addr < t.Base || addr >= t.End {
		return true
	}
	region := t.region(addr)
	now := s.cu.CurrentTime()
	ready, ok := t.Regions[region]
	if !ok {
		wave := wf.state()
		since := wave.RegionCandidate.start(addr, wave.Execution.FetchEpoch, now)
		// An untagged region releases its first block only on demand.
		// This can forgo read-ahead even on a native page's first lookup,
		// where the probe adds no service cycles.
		if !s.needsRegion(wf, addr) {
			return false
		}
		warm := g.Request.Payload.(protocol.MapWGReq).InstructionWindows
		spec := &s.cu.comp.Spec
		ready = t.start(region, addr, spec.InstructionTranslation, warm, spec.Freq, since)
	}
	if ready > now {
		s.cu.comp.TickAt(ready)
		return false
	}
	return true
}

// A redirect needs its target immediately. On a sequential stream, wait
// for the next instruction to need bytes in the unseen region. Looking at
// only the first byte misses split instructions with an inline literal.
// Don't translate fall-through bytes beyond an unresolved branch.
func (s *SchedulerImpl) needsRegion(wf *Wavefront, addr uint64) bool {
	if isRedirectedStream(wf) {
		return true
	}
	st := wf.execution()
	if st.State != wavefront.WfReady {
		return false
	}
	if st.PC >= addr {
		return true
	}
	if st.ToIssueID != 0 || st.PC < st.InstBufferStartPC ||
		st.InstBufferStartPC+uint64(len(st.InstBuffer)) < addr {
		return false
	}
	_, err := s.cu.Decoder.Decode(st.InstBuffer[st.PC-st.InstBufferStartPC:])
	return err != nil
}

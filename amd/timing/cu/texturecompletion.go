package cu

import (
	"math/bits"
	"slices"

	"github.com/sarchlab/akita/v5/sim/timing"
)

// Each SIMD16 beat has 16 dword positions. Count distinct words contending
// for a position within one beat; repeated reads of the same word broadcast.
func readPositionDepth(addrs *[64]uint64, mask uint64, bytesPerLane int) int {
	seen := make(map[uint64]bool, 16)
	depth := 0
	for base := 0; base < len(addrs); base += 16 {
		clear(seen)
		var occupancy [16]int
		for active := uint16(mask >> base); active != 0; active &= active - 1 {
			addr := addrs[base+bits.TrailingZeros16(active)]
			words := (int(addr%4) + bytesPerLane + 3) / 4
			for i := range words {
				word := addr/4 + uint64(i)
				if seen[word] {
					continue
				}
				seen[word] = true
				pos := word % uint64(len(occupancy))
				occupancy[pos]++
				depth = max(depth, occupancy[pos])
			}
		}
	}
	return depth
}

// In-order TD writeback makes FirstReadWrittenAt valid until this load's
// last data batch. Reads completing while a CU notification is pending can
// share it. Each load retains its own visibility deadline.
func (u *textureUnit) scheduleReadNotice(b textureBatch) timing.VTimeInPicoSec {
	c := u.cu.comp
	s := u.state()
	now, period := c.CurrentTime(), c.Spec.Freq.Period()
	spec := c.Spec.Texture
	tail := spec.ReadNoticeAfterLastWrite + (b.ReadDepth-1)*spec.ExtraWordHalfCycles/2
	at := max(b.HandedOffAt+timing.VTimeInPicoSec(spec.ReadNoticeAfterHandoff)*period,
		s.FirstReadWrittenAt+timing.VTimeInPicoSec(spec.ReadNoticeAfterFirstWrite)*period,
		now+timing.VTimeInPicoSec(tail)*period)
	if s.ReadNoticeAt > now {
		at = min(at, s.ReadNoticeAt)
	} else {
		s.ReadNoticeAt = at
	}
	return at
}

// TD writes results in order. A younger writeback may share an outstanding
// notification, but cannot retire its counter credit before an older TD writeback.
// Independent VM counter users (e.g. FLAT to LDS) complete on their own path.
func (w *WaveState) recordVMCompletion(at, now timing.VTimeInPicoSec) {
	pending := w.VMCompletionTimes
	first := 0
	for first < len(pending) && pending[first] <= now {
		first++
	}
	pending = slices.Delete(pending, 0, first)
	if n := len(pending); n > 0 {
		at = max(at, pending[n-1])
	}
	if at > now {
		pending = append(pending, at)
	}
	w.VMCompletionTimes = pending
}

// Called once the number still in the memory units fits the wait threshold.
// The remaining allowance can be used by the youngest TD writebacks. Expired
// deadlines form a prefix: if the selected deadline has passed, the required
// prefix is already visible without modifying the queue on every wait.
func (w *WaveState) vmCountReadyAt(limit int) timing.VTimeInPicoSec {
	allowed := limit - w.Execution.OutstandingVectorMemAccess
	lastRequired := len(w.VMCompletionTimes) - allowed - 1
	if lastRequired < 0 {
		return 0
	}
	return w.VMCompletionTimes[lastRequired]
}

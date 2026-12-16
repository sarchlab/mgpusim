package cu

import (
	"math/bits"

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
// share it. A wave still waits for its own latest outstanding notification.
func (u *textureUnit) publishReadCompletion(b textureBatch) {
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
	w := u.cu.wave(b.Wave).state()
	w.VectorReadVisibleAt = max(w.VectorReadVisibleAt, at)
	if n := c.Spec.IssueTiming.ReadResumeCycles; n > 0 {
		w.Issue.VectorReady = max(w.Issue.VectorReady, c.Spec.Freq.NCyclesLater(n, at))
	}
}

package trace

import (
	"math/bits"
	"strings"
)

// GlobalLineSize is the cache line size that GlobalLines groups addresses by,
// and GlobalSectorSize the sector size of its sector masks (the L1 and L2 of
// NVIDIA GPUs since Volta allocate 128-byte lines and move 32-byte sectors).
const (
	GlobalLineSize   = 128
	GlobalSectorSize = 32
	globalSectorMask = 1<<(GlobalLineSize/GlobalSectorSize) - 1 // 4 sectors: bits 0-3
)

// IsGlobalMemOpcode reports whether a SASS opcode is a global load or store
// that the simulator sends to the L1/L2 caches.
func IsGlobalMemOpcode(op string) bool {
	return strings.HasPrefix(op, "LDG") || strings.HasPrefix(op, "STG")
}

// GlobalLines returns the cache lines that a warp-wide global access touches,
// in the order of the first lane that touches each line. Each entry is the
// line address (a multiple of GlobalLineSize) with the mask of the 32-byte
// sectors used in its low bits: bit i is the sector at line+32*i. Each thread
// accesses width bytes from its address.
func GlobalLines(addrs []uint64, width int) []uint64 {
	w := uint64(max(width, 1))
	lines := make([]uint64, 0, 4)

	for _, a := range addrs {
		for s := a / GlobalSectorSize; s <= (a+w-1)/GlobalSectorSize; s++ {
			line := s * GlobalSectorSize / GlobalLineSize * GlobalLineSize
			bit := uint64(1) << (s % (GlobalLineSize / GlobalSectorSize))
			found := false

			for i := range lines {
				if lines[i]&^globalSectorMask == line {
					lines[i] |= bit
					found = true

					break
				}
			}

			if !found {
				lines = append(lines, line|bit)
			}
		}
	}

	return lines
}

// LaneAddresses returns the address of every active thread of a memory
// instruction, in lane order, from its address fields. An instruction without
// active threads has none. Compress 0 (kept only by non-global accesses, see
// deltasFromAddresses) gives only its first address.
func LaneAddresses(inst *InstructionTrace) []uint64 {
	if inst.Mask == 0 {
		return nil
	}

	switch inst.AddressCompress {
	case 1:
		addrs := make([]uint64, bits.OnesCount64(inst.Mask))
		for i := range addrs {
			addrs[i] = uint64(int64(inst.MemAddress) + int64(i)*int64(inst.MemAddressSuffix1))
		}

		return addrs
	case 2:
		addrs := make([]uint64, 0, len(inst.MemAddressSuffix2)+1)
		a := inst.MemAddress
		addrs = append(addrs, a)
		for _, d := range inst.MemAddressSuffix2 {
			a = uint64(int64(a) + d)
			addrs = append(addrs, a)
		}

		return addrs
	default:
		return []uint64{inst.MemAddress}
	}
}

// LineAddress and LineSectors split a GlobalLines entry.
func LineAddress(entry uint64) uint64 { return entry &^ globalSectorMask }

// LineSectors returns the number of sectors that a GlobalLines entry uses.
func LineSectors(entry uint64) int { return bits.OnesCount64(entry & globalSectorMask) }

// LineSectorMask returns the sectors that a GlobalLines entry uses: bit i is
// the i-th sector of the line.
func LineSectorMask(entry uint64) uint64 { return entry & globalSectorMask }

// LineSectorRange returns the first byte and one past the last byte of the
// sectors that a GlobalLines entry uses.
func LineSectorRange(entry uint64) (uint64, uint64) {
	line, mask := LineAddress(entry), entry&globalSectorMask
	lo := uint64(bits.TrailingZeros64(mask))
	hi := uint64(64 - bits.LeadingZeros64(mask))

	return line + lo*GlobalSectorSize, line + hi*GlobalSectorSize
}

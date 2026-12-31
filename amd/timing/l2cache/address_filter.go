package l2cache

import "github.com/sarchlab/akita/v5/mem/memcontrolprotocol"

// addressFilter selects aligned units of 1<<log2UnitSize bytes (cache lines or
// pages): the units that a range intersects, the units of a list of
// addresses, or every unit when the request names neither.
type addressFilter struct {
	log2UnitSize uint64
	all          bool
	units        map[uint64]bool
	hasRange     bool
	first, last  uint64
}

// newAddressFilter returns the filter of addresses, or of r when hasRange is set. r must
// then be valid.
func newAddressFilter(
	addresses []uint64,
	hasRange bool,
	r memcontrolprotocol.AddressRange,
	log2UnitSize uint64,
) addressFilter {
	f := addressFilter{log2UnitSize: log2UnitSize}

	switch {
	case hasRange:
		f.hasRange = true
		f.first, f.last = r.Bounds(log2UnitSize)
	case len(addresses) == 0:
		f.all = true
	default:
		f.units = make(map[uint64]bool, len(addresses))
		for _, a := range addresses {
			f.units[a>>log2UnitSize<<log2UnitSize] = true
		}
	}

	return f
}

// Matches reports whether the filter selects the unit that contains addr.
func (f addressFilter) Matches(addr uint64) bool {
	if f.all {
		return true
	}

	unit := addr >> f.log2UnitSize << f.log2UnitSize
	if f.hasRange {
		return f.first <= unit && unit <= f.last
	}

	return f.units[unit]
}

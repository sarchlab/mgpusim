package smsp

import (
	"fmt"
)

type ResourcePool struct {
	IntUnitCapacity     int
	FP32UnitCapacity    int
	FP64UnitCapacity    int
	TensorUnitCapacity  int
	LdStUnitCapacity    int
	SpecialUnitCapacity int

	IntUnitsAvailable     int
	FP32UnitsAvailable    int
	FP64UnitsAvailable    int
	TensorUnitsAvailable  int
	LdStUnitsAvailable    int
	SpecialUnitsAvailable int

	// BusyCycles[unit] counts the cycles left before the unit accepts its
	// next instruction (see IssueInterval). Unlike the per-cycle
	// availability above it carries over from one cycle to the next.
	BusyCycles []int
}

func NewH100SMSPResourcePool() *ResourcePool {
	rp := &ResourcePool{
		IntUnitCapacity:     16,
		FP32UnitCapacity:    32,
		FP64UnitCapacity:    16,
		TensorUnitCapacity:  8,
		LdStUnitCapacity:    4,
		SpecialUnitCapacity: 4,
	}
	rp.Reset()
	return rp
}

// AdvanceCycle starts a new cycle for the issue intervals.
func (rp *ResourcePool) AdvanceCycle() {
	for i, b := range rp.BusyCycles {
		if b > 0 {
			rp.BusyCycles[i] = b - 1
		}
	}
}

// Busy reports whether unit is still accepting an earlier instruction.
func (rp *ResourcePool) Busy(unit ExecUnitKind) bool {
	return unit != UnitNone && int(unit) < len(rp.BusyCycles) && rp.BusyCycles[unit] > 0
}

// Occupy makes unit take no other instruction for the next interval-1
// cycles.
func (rp *ResourcePool) Occupy(unit ExecUnitKind, interval int) {
	if unit == UnitNone || interval <= 1 {
		return
	}
	for len(rp.BusyCycles) <= int(unit) {
		rp.BusyCycles = append(rp.BusyCycles, 0)
	}
	rp.BusyCycles[unit] = interval
}

// AnyBusy reports whether some unit is within an issue interval.
func (rp *ResourcePool) AnyBusy() bool {
	for _, b := range rp.BusyCycles {
		if b > 0 {
			return true
		}
	}
	return false
}

func (rp *ResourcePool) Reset() {
	rp.IntUnitsAvailable = rp.IntUnitCapacity
	rp.FP32UnitsAvailable = rp.FP32UnitCapacity
	rp.FP64UnitsAvailable = rp.FP64UnitCapacity
	rp.TensorUnitsAvailable = rp.TensorUnitCapacity
	rp.LdStUnitsAvailable = rp.LdStUnitCapacity
	rp.SpecialUnitsAvailable = rp.SpecialUnitCapacity
}

func (rp *ResourcePool) Reserve(unit ExecUnitKind) bool {
	switch unit {
	case UnitNone, UnitShuffle: // the shuffle unit is limited by its issue interval only
		return true
	case UnitInt:
		if rp.IntUnitsAvailable <= 0 {
			return false
		}
		rp.IntUnitsAvailable--
	case UnitFP32:
		if rp.FP32UnitsAvailable <= 0 {
			return false
		}
		rp.FP32UnitsAvailable--
	case UnitFP64:
		if rp.FP64UnitsAvailable <= 0 {
			return false
		}
		rp.FP64UnitsAvailable--
	case UnitTensor:
		if rp.TensorUnitsAvailable <= 0 {
			return false
		}
		rp.TensorUnitsAvailable--
	case UnitLdSt:
		if rp.LdStUnitsAvailable <= 0 {
			return false
		}
		rp.LdStUnitsAvailable--
	case UnitSpecial:
		if rp.SpecialUnitsAvailable <= 0 {
			return false
		}
		rp.SpecialUnitsAvailable--
	default:
		panic(fmt.Sprintf("Reserve: unknown execution unit type %v", unit))
	}
	return true
}

func (rp *ResourcePool) Release(unit ExecUnitKind) {
	switch unit {
	case UnitNone, UnitShuffle:
		return
	case UnitInt:
		if rp.IntUnitsAvailable < rp.IntUnitCapacity {
			rp.IntUnitsAvailable++
		}
	case UnitFP32:
		if rp.FP32UnitsAvailable < rp.FP32UnitCapacity {
			rp.FP32UnitsAvailable++
		}
	case UnitFP64:
		if rp.FP64UnitsAvailable < rp.FP64UnitCapacity {
			rp.FP64UnitsAvailable++
		}
	case UnitTensor:
		if rp.TensorUnitsAvailable < rp.TensorUnitCapacity {
			rp.TensorUnitsAvailable++
		}
	case UnitLdSt:
		if rp.LdStUnitsAvailable < rp.LdStUnitCapacity {
			rp.LdStUnitsAvailable++
		}
	case UnitSpecial:
		if rp.SpecialUnitsAvailable < rp.SpecialUnitCapacity {
			rp.SpecialUnitsAvailable++
		}
	default:
		panic(fmt.Sprintf("Release: unknown execution unit type %v", unit))
	}
}

func (rp *ResourcePool) String() string {
	return fmt.Sprintf(
		"Int %d/%d, FP32 %d/%d, FP64 %d/%d, Tensor %d/%d, LdSt %d/%d, Special %d/%d",
		rp.IntUnitsAvailable, rp.IntUnitCapacity,
		rp.FP32UnitsAvailable, rp.FP32UnitCapacity,
		rp.FP64UnitsAvailable, rp.FP64UnitCapacity,
		rp.TensorUnitsAvailable, rp.TensorUnitCapacity,
		rp.LdStUnitsAvailable, rp.LdStUnitCapacity,
		rp.SpecialUnitsAvailable, rp.SpecialUnitCapacity,
	)
}

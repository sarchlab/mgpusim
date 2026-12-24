package dispatching

import (
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/protocol"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/resource"
)

// perDieAlgorithm assigns successive work-groups of the selected grid to
// successive XCDs. Each XCD maps its work-groups to its own contiguous group
// of CUs independently, even if another XCD is waiting for resources.
//
// With cursorStride > 0 an XCD's cursor continues across kernels: the next
// kernel starts on the group of cursorStride CUs after the one that took the
// XCD's last work-group, instead of on the XCD's first CU again.
type perDieAlgorithm struct {
	gridForDie   func(int) kernels.GridBuilder
	ids          interface{ NewID() uint64 }
	cuPool       resource.CUResourcePool
	numDies      int
	cursorStride int

	state func() *AlgorithmState
}

// NumDies returns the number of dies the algorithm dispatches across.
func (a *perDieAlgorithm) NumDies() int {
	return a.numDies
}

// StartNewKernel gives each XCD a cursor over its share of the launch.
func (a *perDieAlgorithm) StartNewKernel(info kernels.KernelLaunchInfo) {
	gb := kernels.NewGridBuilder(a.ids)
	gb.SetKernel(info)
	state := a.state()
	state.NumWG = gb.NumWG()
	state.Dispatched = 0
	state.CUsPerDie = a.cuPool.NumCU() / a.numDies
	state.Partitions = make([]PartitionState, a.numDies)
	if a.cursorStride > 0 && len(state.DieNextCU) != a.numDies {
		state.DieNextCU = make([]int, a.numDies)
	}
	for die := range state.Partitions {
		state.Partitions[die] = PartitionState{
			Count:   PartitionCount(state.NumWG, a.numDies, die),
			FirstCU: die * state.CUsPerDie,
			Grid:    gb.Snapshot(),
		}
		if a.cursorStride > 0 {
			state.Partitions[die].NextCU = state.DieNextCU[die]
		}
	}
}

// PartitionCount returns the number of work-groups assigned to one XCD
// when successive groups of the selected grid stripe across dies.
func PartitionCount(groups, dies, die int) int {
	return (groups + dies - 1 - die) / dies
}

// NumWG returns the total number of work-groups across all dies.
func (a *perDieAlgorithm) NumWG() int {
	return a.state().NumWG
}

// HasNext reports whether any die still has work-groups to dispatch.
func (a *perDieAlgorithm) HasNext() bool {
	return a.state().Dispatched < a.state().NumWG
}

// Next is unused on the per-die path (the dispatcher drives dies via
// NextForDie). It returns an invalid location.
func (a *perDieAlgorithm) Next() dispatchLocation {
	return dispatchLocation{}
}

// NextForDie returns the next work-group to dispatch on the given die, placed on
// the die's next compute unit (round-robin). It returns an invalid location when
// the die's block is exhausted or no CU on the die can currently host the WG (in
// which case the pulled WG is held and retried on a later call).
func (a *perDieAlgorithm) NextForDie(die int) dispatchLocation {
	ds := &a.state().Partitions[die]
	if ds.Dispatched >= ds.Count {
		return dispatchLocation{}
	}

	wg := currentWG(ds.Current)
	if wg == nil {
		if a.gridForDie != nil {
			wg = a.gridForDie(die).NextWG()
		} else {
			wg = ds.nextWG(die, a.numDies, a.ids)
		}
		ds.Current = retainWG(wg)
	}

	loc := ds.reserve(wg, a.cuPool, a.state().CUsPerDie)
	if loc.valid {
		if a.cursorStride > 0 {
			a.state().DieNextCU[die] = ds.NextStart(a.cursorStride, a.state().CUsPerDie)
		}
		a.state().Dispatched++
	}
	return loc
}

// NextStart advances a persistent placement cursor to the next CU group.
func (ds *PartitionState) NextStart(stride, n int) int {
	if stride == 0 {
		return 0
	}
	return ((ds.NextCU-1)/stride + 1) * stride % n
}

// Index relative to the selected launch, preserving the original grid IDs
// when the launch is itself a Unified GPU partition.
func (ds *PartitionState) nextWG(die, dies int, ids interface{ NewID() uint64 }) *kernels.WorkGroup {
	index := uint64(die + ds.Dispatched*dies)
	if ds.Grid.Selection.Partitioned {
		index += ds.Grid.Selection.First
	}
	ds.Grid.Seek(index)
	return kernels.NextWorkGroup(&ds.Grid, ids)
}

// ReserveLocal selects one WG of this XCD, retaining it across blocked ticks.
func (ds *PartitionState) ReserveLocal(
	die, dies int, ids interface{ NewID() uint64 }, pool resource.CUResourcePool,
	sizes []int, rotation *Rotation,
) Location {
	if ds.Dispatched >= ds.Count {
		return Location{}
	}
	wg := currentWG(ds.Current)
	if wg == nil {
		wg = ds.nextWG(die, dies, ids)
		ds.Current = retainWG(wg)
	}
	if len(sizes) == 0 {
		return saveLocation(ds.reserve(wg, pool, pool.NumCU()))
	}
	var loc dispatchLocation
	rotation.Reserve(sizes, func(offset int) bool {
		loc = ds.tryCU(wg, pool, offset)
		return loc.valid
	})
	return saveLocation(loc)
}

func (ds *PartitionState) reserve(wg *kernels.WorkGroup, pool resource.CUResourcePool, n int) dispatchLocation {
	for k := 0; k < n; k++ {
		if loc := ds.tryCU(wg, pool, (ds.NextCU+k)%n); loc.valid {
			return loc
		}
	}
	return dispatchLocation{}
}

func (ds *PartitionState) tryCU(wg *kernels.WorkGroup, pool resource.CUResourcePool, offset int) dispatchLocation {
	cuID := ds.FirstCU + offset
	cu := pool.GetCU(cuID)
	locations, ok := cu.ReserveResourceForWG(wg)
	if !ok {
		return dispatchLocation{}
	}

	dispatch := dispatchLocation{
		valid: true,
		cu:    cu.DispatchingPort(),
		cuID:  cuID,
		wg:    wg,
	}
	dispatch.locations = make([]protocol.WfDispatchLocation, len(locations))
	for i, location := range locations {
		dispatch.locations[i] = protocol.WfDispatchLocation(location)
	}

	ds.Current = Location{}
	ds.Dispatched++
	ds.NextCU = offset + 1
	return dispatch
}

// FreeResources marks the dispatched location's resources available.
func (a *perDieAlgorithm) FreeResources(location dispatchLocation) {
	a.cuPool.GetCU(location.cuID).FreeResourcesForWG(location.wg)
}

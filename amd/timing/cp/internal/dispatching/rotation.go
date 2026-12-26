package dispatching

import "slices"

// Rotation belongs to one HWS queue slot. SEs are indexed in issue order.
// The cursors persist across launches, but each grid starts a fresh sweep.
type Rotation struct {
	NextSE, SweepSE int
	NextCU          []int
	Used            []bool
}

// NewRotation allocates the cursors for an XCD partitioned into shader engines.
// An empty layout leaves placement to the flat cursor.
func NewRotation(sizes []int, numCU int) Rotation {
	if len(sizes) == 0 {
		return Rotation{}
	}
	remaining := numCU
	for _, size := range sizes {
		if size <= 0 || size > remaining {
			panic("hws: invalid shader engine size")
		}
		remaining -= size
	}
	if remaining != 0 {
		panic("hws: shader engines must cover all local CUs")
	}
	return Rotation{NextCU: make([]int, len(sizes)), Used: make([]bool, numCU)}
}

// StartGrid saves the observed starting engine for all full sweeps in
// this dispatch. A partial final sweep determines the next dispatch's start.
func (r *Rotation) StartGrid() {
	r.SweepSE = r.NextSE
	clear(r.Used)
}

// Reserve prefers CUs not yet visited this sweep. If they are all blocked,
// try the visited ones too. Commit both cursors only on successful reservation.
func (r *Rotation) Reserve(sizes []int, try func(int) bool) bool {
	for _, used := range [...]bool{false, true} {
		for i := range sizes {
			se := (r.NextSE + i) % len(sizes)
			base := 0
			for _, n := range sizes[:se] {
				base += n
			}
			for k := range sizes[se] {
				cu := (r.NextCU[se] + k) % sizes[se]
				id := base + cu
				if r.Used[id] != used || !try(id) {
					continue
				}
				r.NextSE = (se + 1) % len(sizes)
				r.NextCU[se] = (cu + 1) % sizes[se]
				r.Used[id] = true
				if !slices.Contains(r.Used, false) {
					clear(r.Used)
					r.NextSE = r.SweepSE
				}
				return true
			}
		}
	}
	return false
}

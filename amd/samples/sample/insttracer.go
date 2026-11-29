package sample

import (
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/tebeka/atexit"
)

// instTracer can trace the number of instruction completed.
type instTracer struct {
	tasks.NopObserver

	count     uint64
	simdCount uint64
	maxCount  uint64

	// Count only instructions whose start this reporter observed, including after restore.
	inflightInst map[uint64]struct{}
}

// newInstTracer creates a tracer that can count the number of instructions.
func newInstTracer() *instTracer {
	t := &instTracer{
		inflightInst: make(map[uint64]struct{}),
	}
	return t
}

// newInstStopper with stop the execution after a given number of instructions
// is retired.
func newInstStopper(maxInst uint64) *instTracer {
	t := &instTracer{
		maxCount:     maxInst,
		inflightInst: make(map[uint64]struct{}),
	}
	return t
}

func (t *instTracer) TaskStarted(task tasks.Task) {
	if task.Kind != "inst" {
		return
	}

	t.inflightInst[task.ID] = struct{}{}
}

func (t *instTracer) TaskEnded(task tasks.Task) {
	_, found := t.inflightInst[task.ID]
	if !found {
		return
	}

	if task.What == "VALU" {
		t.simdCount++
	}

	delete(t.inflightInst, task.ID)

	t.count++

	if t.maxCount > 0 && t.count >= t.maxCount {
		atexit.Exit(0)
	}
}

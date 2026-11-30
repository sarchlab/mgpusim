package sample

import (
	"sync"

	"github.com/sarchlab/akita/v5/sim/tasks"
)

// reportTagCounts counts tag occurrences for one cache or TLB.
type reportTagCounts struct {
	tasks.NopObserver
	mu     sync.Mutex
	counts map[string]uint64
}

func newReportTagCounts() *reportTagCounts {
	return &reportTagCounts{counts: make(map[string]uint64)}
}

func (t *reportTagCounts) TagAdded(tag tasks.Tag) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.counts[tag.What]++
}

func (t *reportTagCounts) TagCount(name string) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.counts[name]
}

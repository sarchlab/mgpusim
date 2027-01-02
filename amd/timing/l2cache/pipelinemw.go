package l2cache

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
)

// pipelineMW runs the writeback cache's data pipeline. It holds only
// references: the component, the storage, and the pipeline stages. All mutable state is in comp.State.
type pipelineMW struct {
	comp  *Comp
	names taskNames

	storage *mem.Storage

	topParser   *topParser
	writeBuffer *writeBufferStage
	dirStage    *directoryStage
	bankStages  []*bankStage
	mshrStage   *mshrStage
}

// taskNames are the full names of the places in the cache where its tasks
// happen. Every transaction passes several of them, observed or not, so they
// are built once.
type taskNames struct {
	dirStageBuf, tagPort, dirPipeline, bank, fill, bottom, evict string
}

func makeTaskNames(owner string) taskNames {
	return taskNames{
		dirStageBuf: owner + ".dir_stage_buf",
		tagPort:     owner + ".tag_port",
		dirPipeline: owner + ".dir_pipeline",
		bank:        owner + ".bank",
		fill:        owner + ".fill",
		bottom:      owner + ".Bottom",
		evict:       owner + ".evict",
	}
}

// createInternalStages creates the pipeline stages, one bank stage per bank.
func (m *pipelineMW) createInternalStages() {
	spec := m.comp.Spec

	m.topParser = &topParser{cache: m}
	m.dirStage = &directoryStage{cache: m}

	numBanks := spec.NumBanks
	m.bankStages = make([]*bankStage, numBanks)
	for i := 0; i < numBanks; i++ {
		m.bankStages[i] = &bankStage{
			cache:         m,
			bankID:        i,
			pipelineWidth: spec.BankWidth,
		}
	}

	m.mshrStage = &mshrStage{cache: m}
	m.writeBuffer = &writeBufferStage{cache: m}
}

// Spec returns the immutable specification.
func (m *pipelineMW) Spec() Spec {
	return m.comp.Spec
}

// topPort returns the Top port.
func (m *pipelineMW) topPort() messaging.Port {
	return m.comp.Ports.Top
}

// bottomPort returns the Bottom port.
func (m *pipelineMW) bottomPort() messaging.Port {
	return m.comp.Ports.Bottom
}

// findPort resolves an address to the lower-memory port that serves it.
func (m *pipelineMW) findPort(address uint64) messaging.RemotePort {
	return m.comp.Spec.Bottom.Find(address)
}

// Handle runs one cycle of the cache pipeline, unless the cache is paused. When
// the cycle makes no progress, the cache sleeps until a pipeline item is due.
func (m *pipelineMW) Handle(_ timing.Event) bool {
	next := &m.comp.State
	cycle := m.currentCycle()

	if cacheState(next.CacheState) == cacheStatePaused {
		m.freezePipelines(cycle)
		return false
	}
	m.resumePipelines(cycle)

	madeProgress := m.runPipeline()
	if !madeProgress {
		m.scheduleWake()
	}

	return madeProgress
}

// currentCycle returns the clock cycle of the current simulation time.
func (m *pipelineMW) currentCycle() uint64 {
	return m.comp.Spec.Freq.Cycle(m.comp.CurrentTime())
}

// freezePipelines stops pipeline time at the end of the previous cycle: the
// tick that observes the pause does no pipeline work.
func (m *pipelineMW) freezePipelines(cycle uint64) {
	next := &m.comp.State
	for i := range next.BankPipelines {
		next.BankPipelines[i].Pause()
	}

	// Pause treats the clock as the current edge, which is the step this cycle
	// would run first.
	step := m.dirAdmissionStep(cycle)
	next.DirStep = step + 1
	next.DirPipeline.Pause()
	next.DirStep = step
}

// resumePipelines discards the paused cycles, so this tick is the first cycle
// of pipeline work after the freeze.
func (m *pipelineMW) resumePipelines(cycle uint64) {
	next := &m.comp.State
	for i := range next.BankPipelines {
		next.BankPipelines[i].Resume()
	}

	// Resume treats the clock as the current edge, as in freezePipelines.
	step := m.dirAdmissionStep(cycle)
	next.DirStep = step + 1
	next.DirPipeline.Resume()
	next.DirStep = step
}

// dirAdmissionStep returns the directory step at which the next run in cycle
// admits transactions.
func (m *pipelineMW) dirAdmissionStep(cycle uint64) uint64 {
	return max(cycle*uint64(m.comp.Spec.NumReqPerCycle), m.comp.State.DirStep)
}

// scheduleWake asks for a tick at the next cycle a pipeline item becomes ready.
// Work blocked on anything else resumes through a port notification or through
// the progress of the stage that unblocks it.
func (m *pipelineMW) scheduleWake() {
	next := &m.comp.State
	spec := m.comp.Spec
	wake, found := timing.VTimeInPicoSec(0), false
	consider := func(at timing.VTimeInPicoSec) {
		if !found || at < wake {
			wake, found = at, true
		}
	}

	for i := range next.BankPipelines {
		if due, ok := next.BankPipelines[i].NextReadyTime(); ok {
			consider(due)
		}
	}
	if due, ok := next.DirPipeline.NextReadyTime(); ok {
		// Step s runs in cycle (s-1)/NumReqPerCycle.
		cycle := (uint64(due) - 1) / uint64(spec.NumReqPerCycle)
		consider(timing.VTimeInPicoSec(cycle) * spec.Freq.Period())
	}

	if found {
		m.comp.TickAt(wake)
	}
}

func (m *pipelineMW) runPipeline() bool {
	madeProgress := false

	spec := m.comp.Spec

	next := &m.comp.State
	n := spec.NumReqPerCycle
	for i := 0; i < n && (next.HasProcessingMSHREntry || next.MSHRStageBuf.Size() != 0); i++ {
		madeProgress = m.mshrStage.Tick() || madeProgress
	}

	for _, bs := range m.bankStages {
		madeProgress = bs.Tick() || madeProgress
	}

	// The transport delivers new arrivals between component ticks. Retry
	// pending internal work, but avoid polling idle ports for every lane.
	for range n {
		if !m.writeBuffer.Tick() {
			if len(next.PendingEvictionIndices) == 0 && next.WriteBufferBuf.Size() == 0 {
				break
			}
		} else {
			madeProgress = true
		}
	}
	madeProgress = m.runDirectory(n) || madeProgress
	for range n {
		if !m.topParser.Tick() {
			if next.Maintenance.Command == 0 && len(next.Maintenance.Deferred) == 0 {
				break
			}
		} else {
			madeProgress = true
		}
	}

	return madeProgress
}

// runDirectory preserves every admission step, including steps following a
// blocked head. Only a completely empty directory can advance in bulk.
func (m *pipelineMW) runDirectory(n int) bool {
	next := &m.comp.State
	madeProgress := false
	for i := 0; i < n; i++ {
		if next.DirStageBuf.Size() == 0 && next.DirPostPipelineBuf.Size() == 0 &&
			next.DirPipeline.Size() == 0 {
			next.DirStep = m.dirAdmissionStep(m.currentCycle()) + uint64(n-i)
			break
		}
		madeProgress = m.dirStage.Tick() || madeProgress
	}
	return madeProgress
}

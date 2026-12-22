package driver

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const GPUPortName = "GPU"

// PageMigrationPortName names the port that sends the page-migration
// commands to the command processors and receives their answers.
const PageMigrationPortName = "PageMigration"

// MigrationNotificationPortName names the port that receives the fault
// notifications of the MMU and the access-counter notifications of the RDMA
// engines.
const MigrationNotificationPortName = "MigrationNotification"

// Spec is the immutable simulated protocol and timing configuration.
type Spec struct {
	Freq timing.Freq `json:"freq"`

	// UseMagicMemoryCopy copies between the host and the global storage
	// directly, in no time, instead of asking the GPUs. Every copy does,
	// and no cache is flushed for it. That is coherent where the GPUs read
	// and write the global storage themselves, as in emulation. On a timing
	// platform the GPUs keep device memory in caches that such a copy goes
	// around: it misses what is only in a cache, and a cache keeps the
	// lines that it has (see docs/page-migration.md).
	UseMagicMemoryCopy bool `json:"use_magic_memory_copy"`

	// UncachedGPUs says that the GPUs keep no cache of device memory and
	// read and write the global storage themselves, as the emulated GPUs do.
	// Unless it is set, the GPUs are taken to have caches, as on every timing
	// platform, and with UseMagicMemoryCopy the runtime's own copies of code,
	// kernel arguments and packets into memory that a GPU may hold lines of
	// go through the GPUs after a flush, like timed copies, so that a kernel
	// reads the arguments of its own launch and not those of the launch that
	// had the memory before it; the copies of the user keep the magic
	// semantics. With it set, those copies are magic too.
	UncachedGPUs bool `json:"uncached_gpus,omitempty"`

	GPUs []messaging.RemotePort `json:"gpus"`

	// EventSyncDelay is host turnaround after an event-timed launch, before
	// submitting more work to that queue. Zero disables host wait modeling.
	EventSyncDelay timing.VTimeInPicoSec `json:"event_sync_delay"`

	// MaxHostCopyPiecesPerGPU limits the host copy pieces that are sent to a
	// GPU and not answered yet; the others wait here. A command processor
	// keeps a copy that no data mover can take in its FIFO. If that FIFO
	// filled, the next descriptor would wait in the network endpoint that the
	// GPU shares with the data movers, in front of the read responses they
	// need to finish, and the GPU would deadlock. The limit must stay well
	// below the capacity of the command processor's driver port. Zero uses
	// the same limit as DefaultSpec.
	MaxHostCopyPiecesPerGPU int `json:"max_host_copy_pieces_per_gpu"`

	// PageMigration holds the policy and the tuning parameters of page
	// migration. MigrationAgents are the "PageMigration" ports of the GPUs'
	// command processors, by GPU; a platform that migrates pages has one per
	// GPU.
	PageMigration   PageMigrationSpec      `json:"page_migration"`
	MigrationAgents []messaging.RemotePort `json:"migration_agents"`
	// PageTables are in physical-device order: IOMMU, then one walker per GPU.
	PageTables         []PageTableTarget `json:"page_tables"`
	GlobalGPUPageTable bool              `json:"global_gpu_page_table"`
}

// Execution holds the sole mutable copy of a command already taken from gpuruntime.Runtime.
type Execution struct {
	Queue    gpuruntime.CommandQueue
	Command  gpuruntime.Command
	Requests []messaging.Msg

	// WaitsForMigration is set on a memory copy that has not started
	// because a page it uses is migrating.
	WaitsForMigration bool

	// WaitsForFlush is set while Requests are the flushes of every GPU. No
	// piece is sent before the last flush has been answered, so no data moves
	// while a cache may still write back.
	WaitsForFlush bool
	// FlushEnd is the exclusive piece index of the range currently being cleaned.
	FlushEnd int

	// PendingPieces are the pieces of a memory copy that are not sent yet:
	// they wait for the flushes or for MaxHostCopyPiecesPerGPU.
	PendingPieces []hostCopyPiece
}

// eventWait defers queue submission until a host-side event wait ends.
// Scheduled distinguishes queues that already have work to resume from
// those that will see the next submission in a later host phase.
type eventWait struct {
	Until     timing.VTimeInPicoSec
	Scheduled bool
}

// State contains only simulated execution state, never host continuation data.
type State struct {
	Executing      []Execution
	RequestsToSend []messaging.Msg
	EventWaits     map[gpuruntime.CommandQueue]eventWait
	// HostCopiesInFlight counts the unanswered host copy pieces by GPU port.
	HostCopiesInFlight         map[messaging.RemotePort]int
	CommandTasks, RequestTasks map[uint64]uint64

	// PageMigration is the state of the page-migration middleware.
	PageMigration PageMigrationState
	PageTables    pageTableState
}

func (s *State) Initialize(c *Comp) {
	s.EventWaits = make(map[gpuruntime.CommandQueue]eventWait)
	s.CommandTasks = make(map[uint64]uint64)
	s.RequestTasks = make(map[uint64]uint64)
	s.HostCopiesInFlight = make(map[messaging.RemotePort]int)
	s.PageMigration = newPageMigrationState()
	s.PageTables.initialize(c)
}

// Resources are live shared objects supplied before construction.
type Resources struct {
	Runtime       *gpuruntime.Runtime
	PageTable     *vm.PageTable
	GlobalStorage *mem.Storage
}
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]
type Ports struct {
	// Optional groups preserve standalone and fixed-latency wiring.
	PageTable []messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/vm/pagetableprotocol.requester"`
	PageFault []messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/vm/pagefaultprotocol.responder"`
	GPU       messaging.Port   `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.driver"`

	// PageMigration sends the migration commands to the command processors
	// and receives their answers.
	PageMigration messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.driver"`

	// MigrationNotification receives the MMU's fault notifications and the
	// RDMA engines' access-counter notifications. The driver sends nothing
	// on it. It is separate from PageMigration so that notifications that
	// wait for a place in the queue never delay an answer.
	MigrationNotification messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.driver"`
}
type Middlewares struct {
	PageTable *pageTableMW
	Execute   *executionMW
	Migration *migrationMW
}

func (m *Middlewares) Initialize(c *Comp) {
	if c.Spec.MaxHostCopyPiecesPerGPU < 0 {
		panic("driver: MaxHostCopyPiecesPerGPU cannot be negative")
	}

	if err := c.Spec.PageMigration.validate(len(c.Spec.GPUs), len(c.Spec.MigrationAgents)); err != nil {
		panic(err)
	}

	m.PageTable = &pageTableMW{c}
	m.Execute = &executionMW{comp: c}
	m.Migration = &migrationMW{comp: c}
}

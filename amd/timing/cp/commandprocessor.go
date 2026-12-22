package cp

import (
	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/memcontrolprotocol"
	"github.com/sarchlab/akita/v5/monitoring"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/modeling/ticking"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/sampling"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/dispatching"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/internal/resource"
	"github.com/sarchlab/mgpusim/v5/amd/timing/xcd"
)

// Spec contains the immutable configuration of the Command Processor.
type Spec struct {
	AQLPrefetch int               `json:"aql_prefetch"`
	QueueMemory mem.AddressMapper `json:"queue_memory"`
	// AtomicControl releases device-wide atomic updates at the L2 fence.
	AtomicControl messaging.RemotePort `json:"atomic_control"`
	// WritebackL2OnKernelCompletion models the device-scoped release of a
	// private-L2 system before returning the launch completion to the driver.
	WritebackL2OnKernelCompletion bool                   `json:"writeback_l2_on_kernel_completion"`
	Driver                        messaging.RemotePort   `json:"driver"`
	HostMover                     messaging.RemotePort   `json:"host_mover"`
	RDMA                          messaging.RemotePort   `json:"rdma"`
	L1VCaches                     []messaging.RemotePort `json:"l1v_caches"`
	L1SCaches                     []messaging.RemotePort `json:"l1s_caches"`
	L1ICaches                     []messaging.RemotePort `json:"l1i_caches"`
	MALLCaches                    []messaging.RemotePort `json:"mall_caches,omitempty"`
	L2Caches                      []messaging.RemotePort `json:"l2_caches"`

	// Page migration: the Control ports of every address translator
	// (vector, scalar, and instruction) and every TLB of the GPU, and the Top
	// port of the GPU's data mover, which pulls the pages that migrate to
	// this GPU from the other GPUs. The Command Processor is the only sender
	// on these ports.
	AddressTranslators []messaging.RemotePort `json:"address_translators"`
	TLBs               []messaging.RemotePort `json:"tlbs"`
	DataMover          messaging.RemotePort   `json:"data_mover"`

	HWS []messaging.RemotePort `json:"hws,omitempty"`
	CUs []resource.CUConfig    `json:"cus"`

	Freq           timing.Freq `json:"freq"`
	NumDispatchers int         `json:"num_dispatchers"`

	// ConstantKernelLaunchOverhead is the fixed per-kernel launch latency, in
	// cycles, applied to the first kernel launched by a dispatcher.
	ConstantKernelLaunchOverhead int `json:"constant_kernel_launch_overhead"`

	// ConstantKernelOverhead is the fixed overhead, in cycles, after all the
	// work-groups of a kernel complete. When 0, the dispatcher default is
	// used.
	ConstantKernelOverhead int `json:"constant_kernel_overhead"`

	// SubsequentKernelLaunchOverhead is the launch latency, in cycles, for
	// kernels launched after the first one.
	SubsequentKernelLaunchOverhead int `json:"subsequent_kernel_launch_overhead"`

	// WGScalingThreshold is the threshold for WG-count-based scaling of the
	// subsequent kernel launch overhead.
	WGScalingThreshold int `json:"wg_scaling_threshold"`

	// Alg selects the work-group dispatching algorithm: "round-robin",
	// "greedy", "partition", or "per-die". Empty defaults to "round-robin".
	Alg string `json:"alg"`

	// NumDies is the number of dies (XCDs) the "per-die" algorithm dispatches
	// across in parallel.
	NumDies int `json:"num_dies"`

	// WavefrontDispatchCycles is the length of the per-die wavefront dispatch
	// period, in cycles. Only used by the "per-die" algorithm.
	WavefrontDispatchCycles int `json:"wavefront_dispatch_cycles"`

	// WavefrontsPerDispatchPeriod sets the number of wavefronts serviced per
	// WavefrontDispatchCycles. Zero preserves the original cycles-per-wavefront
	// behavior. For W wavefronts the cost is ceil(W * cycles / wavefronts).
	WavefrontsPerDispatchPeriod int `json:"wavefronts_per_dispatch_period"`

	// MinWorkGroupDispatchCycles sets the minimum interval between work-group
	// dispatches on the same die, even if the wavefront cost is lower. Zero
	// disables this minimum.
	MinWorkGroupDispatchCycles int `json:"min_work_group_dispatch_cycles"`

	// The eviction times are what one die takes at an L2 fence to write back
	// and evict one written sector from its private L2. HeldLine is for a
	// line that the die wrote and already held when the kernel started,
	// NewLine for a line that it wrote and first held in this kernel, and
	// Peer for a line that it held and only other dies wrote. Each die
	// evicts its copies one after another, starting when the fence starts,
	// and the fence ends after the slowest die. The times do not follow Freq.
	// Zero skips a time.
	HeldLineEvictionPicoseconds int `json:"held_line_eviction_picoseconds"`
	NewLineEvictionPicoseconds  int `json:"new_line_eviction_picoseconds"`
	PeerEvictionPicoseconds     int `json:"peer_eviction_picoseconds"`

	// WriterEvictionSectorLimit is the most written sectors a die has left
	// to evict from the lines it wrote; it wrote the others back while the
	// kernel ran. Held-line and new-line sectors share the limit, and the
	// held-line sectors count first. Zero means no limit.
	WriterEvictionSectorLimit int `json:"writer_eviction_sector_limit"`

	// The next four fields reproduce what a profiler pass (rocprofv3 PMC or
	// ATT) does to the device between two instrumented dispatches. A kernel
	// that is not instrumented keeps the instruction caches, the L2 contents
	// and the translations of the kernels before it.
	//
	// RestartInstructionStream asks an active L1I to begin a fresh
	// read-ahead stream between non-overlapping workload dispatches.
	RestartInstructionStream bool `json:"restart_instruction_stream"`

	// InvalidateL1IOnKernelStart adds the L1 instruction caches to the
	// kernel-start acquire, so that every kernel starts with cold instruction
	// caches. Otherwise the acquire covers the L1 data caches only.
	InvalidateL1IOnKernelStart bool `json:"invalidate_l1i_on_kernel_start"`

	// InvalidateL2CodeOnKernelStart makes the kernel-start acquire also drop
	// the lines of the kernel's code image (LaunchKernelReq.CodeRanges) from
	// every L2 cache, so that the kernel reads its code from below the L2.
	// The L2 caches keep running, and they keep every other line.
	InvalidateL2CodeOnKernelStart bool `json:"invalidate_l2_code_on_kernel_start"`

	// FlushTLBsOnKernelStart empties every TLB (Spec.TLBs) before a kernel
	// that follows another kernel is admitted.
	FlushTLBsOnKernelStart bool `json:"flush_tlbs_on_kernel_start"`
	// FlushTLBsAfterCopy clears translations on the transition from a
	// driver copy dispatch to an application dispatch. Consecutive
	// application launches retain their warm translations.
	FlushTLBsAfterCopy bool `json:"flush_tlbs_after_copy"`

	// InstructionResumeCycles is how long after the first work-group of a
	// kernel that follows another kernel the invalidated L1 instruction
	// caches take requests again. It needs InvalidateL1IOnKernelStart.
	InstructionResumeCycles int `json:"instruction_resume_cycles"`

	// KernelFloorCycles is the least time from the start of a kernel's
	// dispatch to its completion. Zero means no floor. The release of a
	// kernel runs during ConstantKernelOverhead and the floor, and the kernel
	// completes when all three are over.
	KernelFloorCycles int `json:"kernel_floor_cycles"`

	// IdleExitCycles adds to the launch overhead of a kernel whose request
	// finds the device idle: no kernel is in flight, and the work-groups of
	// the last one ended at least IdleHoldRatio times as long ago as they
	// ran, from the first one dispatched to the last one completed. The
	// first kernel of a run does not pay it. Zero means no delay.
	IdleExitCycles int `json:"idle_exit_cycles"`
	IdleHoldRatio  int `json:"idle_hold_ratio"`

	// IdleAtDispatch samples the idle state for a workload after the start
	// sequence, at the beginning of the tracked dispatch. Otherwise sample
	// it when the request reaches admission.
	IdleAtDispatch bool `json:"idle_at_dispatch"`
	// LongIdleExitCycles replaces IdleExitCycles after LongIdleAfter since
	// the last waves. Zero disables this second level.
	LongIdleAfter      timing.VTimeInPicoSec `json:"long_idle_after"`
	LongIdleExitCycles int                   `json:"long_idle_exit_cycles"`
	// SystemFenceCycles charges a system-scope dispatch once, using the
	// packet acquire as its indicator. Cache release semantics are separate.
	SystemFenceCycles int `json:"system_fence_cycles"`

	// KernelObjectTLB is the Top port of the TLB through which the Command
	// Processor translates the address of a kernel's code object before it
	// admits the kernel, as device DeviceID. Empty means no translation.
	KernelObjectTLB messaging.RemotePort `json:"kernel_object_tlb,omitempty"`
	DeviceID        uint64               `json:"device_id"`
	// KernelObjectLog2PageSize is the log2 of the page size of that TLB. The
	// request names the page that holds the kernel object, which need not
	// start it.
	KernelObjectLog2PageSize uint64 `json:"kernel_object_log2_page_size,omitempty"`

	// PerDieCursorStride makes the cursor of each die of the "per-die"
	// algorithm continue across kernels: a kernel starts on the group of
	// PerDieCursorStride CUs after the one that took the die's last
	// work-group. Zero starts every kernel on the die's first CU.
	PerDieCursorStride int `json:"per_die_cursor_stride"`
}

// Control sequences that the Command Processor can be running. The Command
// Processor runs at most one control sequence at a time. The page-migration
// commands are not control sequences: they run per page, next to each other
// and next to a control sequence (see migration.go).
const (
	ctrlSeqNone          = ""
	ctrlSeqFlush         = "flush"
	ctrlSeqKernelStart   = "kernelStart"
	ctrlSeqKernelRelease = "kernelRelease"
)

// Driver-response kinds queued in State.PendingDriverRsps.
const (
	driverRspFlushDone       = "flushDone"
	driverRspRDMADrainDone   = "rdmaDrainDone"
	driverRspRDMARestartDone = "rdmaRestartDone"
)

// State contains the mutable runtime data of the Command Processor.
type State struct {
	Queues               []aqlQueue
	NextQueue, NextFetch int
	// XCDIssueCycles is the time until each local work-group dispatcher can
	// issue again. Concurrent kernels share the same physical issue links.
	XCDIssueCycles []int
	CopyRecvTasks  map[uint64]uint64
	CopySendTasks  map[uint64]uint64
	FlushTaskID    uint64
	Dispatchers    []dispatching.State
	CUResources    []resource.CUState

	// In-flight memory-copy bookkeeping: cloned request ID -> original
	// request from the driver.
	HostCopies map[uint64]messaging.Msg `json:"host_copies"`

	// Control-sequence bookkeeping. CtrlSeq names the sequence in progress
	// (flush or kernelStart), CtrlStep is the index of the
	// current step within the sequence, and PendingAcks counts the responses
	// that must arrive before the sequence advances to the next step.
	CtrlSeq     string `json:"ctrl_seq"`
	CtrlStep    int    `json:"ctrl_step"`
	PendingAcks uint64 `json:"pending_acks"`

	// Requests from the driver that are being served by a control sequence.
	CurrFlushReq messaging.Msg `json:"curr_flush_req"`

	// KernelStartReqID is the ID of the LaunchKernelReq whose kernel-start
	// L1 invalidation has been started. The request stays in the incoming
	// buffer until the sequence finishes; it is then dispatched and the ID
	// is cleared.
	KernelStartReqID uint64 `json:"kernel_start_req_id"`
	// RestartL1I records the stream boundary for the pending acquire.
	RestartL1I bool `json:"restart_l1i"`
	// KernelStartCode is the code image of that kernel, which the
	// kernel-start sequence drops from the L2 caches with
	// Spec.InvalidateL2CodeOnKernelStart.
	KernelStartCode []memcontrolprotocol.AddressRange `json:"kernel_start_code"`
	// ReleaseKernelID reserves priority for the completed kernel while an
	// earlier page operation or another control sequence is still finishing.
	ReleaseKernelID     uint64 `json:"release_kernel_id"`
	ReleaseTaskID       uint64 `json:"release_task_id"`
	ReleaseReady        bool   `json:"release_ready"`
	WaitingForL2Acquire bool   `json:"waiting_for_l2_acquire"`
	AcquireRemoteWrites bool   `json:"acquire_remote_writes"`

	// LastDispatchWasCopy is set when a dispatch starts. FlushTLBsAfterCopy
	// checks it before admitting the next application kernel.
	LastDispatchWasCopy bool `json:"last_dispatch_was_copy"`

	// Admission follows the launch request at the head of the driver port
	// until the kernel-start sequence takes over (see admission.go).
	// KernelsDone is how many kernels have completed. LastWavesDone is when
	// the work-groups of the last one ended, and LastKernelWaves how long
	// they ran.
	Admission       admissionState        `json:"admission"`
	KernelsDone     uint64                `json:"kernels_done"`
	LastWavesDone   timing.VTimeInPicoSec `json:"last_waves_done"`
	LastKernelWaves timing.VTimeInPicoSec `json:"last_kernel_waves"`
	// L1IResume is the pending restart of the L1 instruction caches that a
	// kernel start left paused (Spec.InstructionResumeCycles).
	L1IResume l1iResumeState `json:"l1i_resume"`

	// FenceStart is when the L2 fence in progress began, and EvictionEnd is
	// when the slowest die has evicted its copies of the lines written before
	// that fence. CtrlWaiting marks a control step that waits for a later
	// time, for which it has asked for a tick; the sequence resumes on the
	// first tick at or after that time.
	FenceStart  timing.VTimeInPicoSec `json:"fence_start"`
	EvictionEnd timing.VTimeInPicoSec `json:"eviction_end"`
	CtrlWaiting bool                  `json:"ctrl_waiting"`

	// Outbound message queues, drained by the control middleware as the
	// corresponding ports become available.
	PendingCacheReqs  []messaging.Msg `json:"pending_cache_reqs"`
	PendingDriverRsps []string        `json:"pending_driver_rsps"`

	// Page migration (see migration.go). PageJobs are the commands of the
	// driver in service, by the ID of the command. CtrlWaits maps the ID of
	// each control request in flight to what waits for its acknowledgement,
	// and MoveJobs the ID of each data-move request to its command. L2Ops
	// are the L2 maintenance of the jobs that are not done, in arrival order,
	// and Shootdown the TLB shootdowns. The other queues hold the messages
	// to send to the translators and TLBs, to the data mover, and to the
	// driver.
	PageJobs               map[uint64]pageJob  `json:"page_jobs"`
	CtrlWaits              map[uint64]ctrlWait `json:"ctrl_waits"`
	MoveJobs               map[uint64]ctrlWait `json:"move_jobs"`
	L2Ops                  []l2Op              `json:"l2_ops"`
	Shootdown              shootdownState      `json:"shootdown"`
	PendingTranslationReqs []messaging.Msg     `json:"pending_translation_reqs"`
	PendingMoveReqs        []messaging.Msg     `json:"pending_move_reqs"`
	PendingMigrationRsps   []messaging.Msg     `json:"pending_migration_rsps"`
}

// Comp is the Command Processor, an Akita component that is responsible for
// receiving requests from the driver and dispatching them to other parts of
// the GPU.
//
// Ports (declared in Build, assigned externally):
//   - "ToDriver": connects to the driver.
//   - "ToHostMover": connects to the host copy mover.
//   - "ToCUs": connects to the Compute Units (dispatching).
//   - "ToCaches": connects to the Control ports of the L1/L2 caches.
//   - "ToRDMA": connects to the Ctrl port of the RDMA engine.
//   - "ToTranslation": connects to the Control ports of the address
//     translators and the TLBs.
//   - "ToDataMover": connects to the Top port of the data mover.
//   - "PageMigration": receives the page-migration commands of the driver.
//   - "ToKernelObjectTLB[0]": connects to the Top port of
//     Spec.KernelObjectTLB; only present when that is set.
type Comp = ticking.Component[Spec, State, Resources, Ports, Middlewares]

type Resources struct {
	XCDDirectory *xcd.Directory
	Monitor      *monitoring.Monitor
	Sampler      *sampling.SampledEngine
}
type Ports struct {
	ToQueue     []messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memprotocol.requester"`
	ToDriver    messaging.Port   `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.cp"`
	ToHostMover messaging.Port   `akita:"role=github.com/sarchlab/akita/v5/mem/datamoverprotocol.requester"`
	ToCUs       messaging.Port   `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.cp"`
	// XCDDispatch is populated for systems with independent XCD dispatch links.
	XCDDispatch []messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.cp"`
	ToCaches    messaging.Port   `akita:"role=github.com/sarchlab/akita/v5/mem/memcontrolprotocol.requester"`
	ToRDMA      messaging.Port   `akita:"role=github.com/sarchlab/mgpusim/v5/amd/timing/rdma.requester"`

	ToTranslation messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/memcontrolprotocol.requester"`
	ToDataMover   messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/datamoverprotocol.requester"`
	PageMigration messaging.Port `akita:"role=github.com/sarchlab/mgpusim/v5/amd/protocol.cp"`

	// ToKernelObjectTLB has one port when Spec.KernelObjectTLB is set.
	ToKernelObjectTLB []messaging.Port `akita:"role=github.com/sarchlab/akita/v5/mem/vm/addrtransprotocol.requester"`
}
type Middlewares struct {
	Data    *cpMiddleware
	Control *ctrlMiddleware
}

func (m *Middlewares) Initialize(c *Comp) {
	m.Data = &cpMiddleware{comp: c, dispatchers: buildDispatchers(c)}
	m.Control = &ctrlMiddleware{comp: c}
}

// dispatcherPorts binds the dispatcher's two connections after native port setup.
type dispatcherPorts struct{ cp *Comp }

func (p dispatcherPorts) GetPortByName(name string) messaging.Port {
	switch name {
	case "ToDriver":
		return p.cp.Ports.ToDriver
	case "ToCUs":
		return p.cp.Ports.ToCUs
	default:
		panic("unknown dispatcher port " + name)
	}
}

// CUInterfaceForCP defines the interface that a CP requires from CU.
type CUInterfaceForCP interface {
	resource.DispatchableCU
}

// CUConfig captures immutable dispatch wiring and capacities for Spec.
type CUConfig = resource.CUConfig

// DescribeCU copies a CU's dispatch wiring and capacities before CP Build.
func DescribeCU(c CUInterfaceForCP) CUConfig { return resource.DescribeCU(c) }

func (s *Spec) validateKernelTiming() {
	if s.KernelFloorCycles < 0 || s.IdleExitCycles < 0 || s.IdleHoldRatio < 0 ||
		s.LongIdleExitCycles < 0 || s.SystemFenceCycles < 0 ||
		s.InstructionResumeCycles < 0 || s.PerDieCursorStride < 0 {
		panic("cp: kernel timing settings must be non-negative")
	}
	if s.LongIdleExitCycles > 0 && (s.LongIdleAfter == 0 || s.IdleExitCycles == 0) {
		panic("cp: LongIdleExitCycles needs positive LongIdleAfter and IdleExitCycles")
	}
}

func (s *State) Initialize(c *Comp) {
	if c.Spec.AQLPrefetch < 0 || c.Spec.AQLPrefetch > 0 && len(c.Ports.ToQueue) != 1 {
		panic("cp: invalid AQL queue configuration")
	}
	if c.Spec.AQLPrefetch > 0 {
		if err := c.Spec.QueueMemory.Validate(); err != nil {
			panic(err)
		}
	}
	if c.Spec.WritebackL2OnKernelCompletion {
		directory := c.Resources.XCDDirectory
		if directory == nil {
			panic("cp: a kernel L2 release requires a write-set directory")
		}
		if err := directory.ValidateControlPorts(c.Spec.L2Caches); err != nil {
			panic("cp: invalid XCD L2 release wiring: " + err.Error())
		}
	}
	if c.Spec.NumDispatchers < 1 {
		panic("cp: at least one dispatcher is required")
	}
	if c.Spec.InstructionResumeCycles > 0 && !c.Spec.InvalidateL1IOnKernelStart {
		panic("cp: InstructionResumeCycles needs InvalidateL1IOnKernelStart")
	}
	if (c.Spec.KernelObjectTLB != "") != (len(c.Ports.ToKernelObjectTLB) == 1) {
		panic("cp: the kernel-object translation needs Spec.KernelObjectTLB and one ToKernelObjectTLB port")
	}
	c.Spec.validateKernelTiming()
	if c.Spec.Alg == "per-die" && (c.Spec.NumDies < 1 ||
		len(c.Spec.CUs) < c.Spec.NumDies || len(c.Spec.CUs)%c.Spec.NumDies != 0) {
		panic("cp: per-die dispatch requires equal nonempty CU partitions")
	}

	s.HostCopies = make(map[uint64]messaging.Msg)
	s.CopyRecvTasks = make(map[uint64]uint64)
	s.CopySendTasks = make(map[uint64]uint64)
	s.PageJobs = make(map[uint64]pageJob)
	s.CtrlWaits = make(map[uint64]ctrlWait)
	s.MoveJobs = make(map[uint64]ctrlWait)
	if n := len(c.Ports.XCDDispatch); n > 0 {
		if c.Spec.Alg != "per-die" || n != c.Spec.NumDies {
			panic("cp: XCD dispatch requires one local link per die")
		}
		if len(c.Spec.HWS) == 0 {
			s.XCDIssueCycles = make([]int, n)
		}
	}
	if len(c.Spec.HWS) == 0 {
		s.CUResources = resource.InitialState(c.Spec.CUs)
	} else if len(c.Spec.HWS) != len(c.Ports.XCDDispatch) {
		panic("cp: missing HWS links")
	}
	for i := 0; i < c.Spec.NumDispatchers; i++ {
		s.Dispatchers = append(s.Dispatchers, dispatching.NewState(c.Spec.Alg, c.Spec.NumDies))
	}
}

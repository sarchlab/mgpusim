package runtime

import (
	"fmt"
	"io"
	"slices"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim/hooking"
	"github.com/sarchlab/akita/v5/sim/modeling"
	"github.com/sarchlab/akita/v5/sim/tasks"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/runtime/internal"
)

// Runtime is the host API and the shared command resource. It never advances
// simulation time and retains no component, engine, or host-result pointers.
type Runtime struct {
	hooking.HookableBase
	name        string
	config      RuntimeSpec
	storage     *mem.Storage
	codeIndex   map[codeKey][]int
	objectIndex *objectIndex
	pageTable   *vm.PageTable
	allocator   internal.MemoryAllocator
	devices     []*internal.Device
	state       runtimeState
}
type codeAddress struct {
	Queue   CommandQueue
	PID     vm.PID
	GPU     int
	Code    insts.CodeObjectValue
	Address Ptr
}
type runtimeState struct {
	NextLaunch               int
	SimulationTask           uint64
	TraceStarted, TraceEnded bool
	NextPID                  uint64
	NextCommand              CommandID
	Contexts                 []contextData
	Queues                   []queueData
	Events                   map[Event]eventState
	Codes                    []codeAddress

	// FreedFrames are the physical pages that FreeMemory has returned to a
	// GPU and that no page has taken since, at most one entry per page of
	// the GPUs. A page that takes one of them recycles it. A page that a GPU
	// hands out without it being here is used for the first time, wherever
	// it is among the pages in use.
	FreedFrames    map[uint64]bool
	MappingChanges []MappingChange

	// ObjectPages are the pages that the allocations smaller than a page
	// share, with the objects in them and the regions whose lines the caches
	// may hold.
	ObjectPages []objectPage
}
type runtimeCheckpoint struct {
	State     runtimeState
	Allocator internal.AllocatorState
}

// NewRuntime constructs and registers the shared resource before Driver.Build.
// spec must describe the same immutable device topology as the driver.
func NewRuntime(
	reg modeling.Simulation, name string, spec RuntimeSpec, pageTable *vm.PageTable, storage *mem.Storage,
) *Runtime {
	if reg == nil || pageTable == nil || storage == nil {
		panic("driver: runtime needs simulation, page table and storage")
	}
	if (spec.CPUPageTableBytes == 0) != (spec.GPUPageTableBytes == 0) {
		panic("runtime: detailed translation requires CPU and GPU page table reservations")
	}
	if spec.AQLSlots < 0 || spec.AQLSlots > 1<<20 || spec.AQLSlots > 0 && spec.Log2PageSize < 6 {
		panic("runtime: invalid AQL ring size or page smaller than a packet")
	}
	if spec.CacheLineBytes&(spec.CacheLineBytes-1) != 0 {
		panic(fmt.Sprintf("runtime: the cache line size %d is not a power of two", spec.CacheLineBytes))
	}
	r := &Runtime{name: name, config: spec, pageTable: pageTable, storage: storage,
		allocator: internal.NewMemoryAllocator(pageTable, spec.Log2PageSize),
		state:     runtimeState{Events: make(map[Event]eventState)}}
	r.config.Devices = slices.Clone(spec.Devices)
	hostBytes := spec.HostMemoryBytes
	if hostBytes == 0 {
		hostBytes = 4 * mem.GB
	}
	r.addDevice(internal.DeviceTypeCPU, DeviceProperties{DRAMSize: hostBytes})
	for _, dev := range spec.Devices {
		r.addDevice(internal.DeviceTypeGPU, dev)
	}
	reg.RegisterResource(r)
	return r
}
func (r *Runtime) addDevice(kind internal.DeviceType, properties DeviceProperties) {
	d := &internal.Device{ID: len(r.devices), Type: kind,
		Properties: internal.DeviceProperties(properties),
		MemState:   internal.NewDeviceMemoryState(r.config.Log2PageSize, internal.AllocatorType(r.config.Allocator))}
	d.SetTotalMemSize(properties.DRAMSize)
	r.allocator.RegisterDevice(d)
	r.devices = append(r.devices, d)
	_, size := r.PageTablePool(d.ID)
	d.ReservePrefix(size, uint64(1)<<r.config.Log2PageSize)
}
func (r *Runtime) Name() string { return r.name }
func (r *Runtime) SaveCheckpoint(w io.Writer) error {
	return modeling.WriteCheckpoint(
		w,
		runtimeCheckpoint{State: r.state, Allocator: internal.SnapshotAllocator(r.allocator, r.devices)},
		nil,
	)
}
func (r *Runtime) LoadCheckpoint(reader io.Reader) error {
	var s runtimeCheckpoint
	if err := modeling.ReadCheckpoint(reader, &s, nil); err != nil {
		return err
	}
	allocator, devices, err := internal.RestoreAllocator(s.Allocator, r.pageTable)
	if err != nil {
		return err
	}
	r.state = s.State
	r.allocator = allocator
	r.devices = devices
	r.codeIndex = nil
	r.objectIndex = nil
	return nil
}
func (r *Runtime) context(h Context) *contextData {
	if h == 0 || uint64(h) > uint64(len(r.state.Contexts)) {
		panic("driver: invalid context handle")
	}
	return &r.state.Contexts[h-1]
}
func (r *Runtime) queue(h CommandQueue) *queueData {
	if h == 0 || uint64(h) > uint64(len(r.state.Queues)) {
		panic("driver: invalid queue handle")
	}
	return &r.state.Queues[h-1]
}

// Init creates an address space and returns its stable handle.
func (r *Runtime) Init() Context {
	r.state.NextPID++
	r.state.Contexts = append(r.state.Contexts, contextData{PID: vm.PID(r.state.NextPID), GPU: 1})
	return Context(len(r.state.Contexts))
}
func (r *Runtime) InitWithExistingPID(h Context) Context {
	pid := r.context(h).PID
	r.state.Contexts = append(r.state.Contexts, contextData{PID: pid, GPU: 1})
	return Context(len(r.state.Contexts))
}
func (r *Runtime) GetNumGPUs() int { return len(r.config.Devices) }

// CacheLineBytes is the largest cache line of the GPUs that the runtime was
// configured with (RuntimeSpec.CacheLineBytes), or zero for the default slot.
func (r *Runtime) CacheLineBytes() uint64 { return r.config.CacheLineBytes }
func (r *Runtime) SelectGPU(h Context, gpu int) {
	if gpu < 1 || gpu >= len(r.devices) {
		panic(fmt.Sprintf("GPU %d is not available", gpu))
	}
	r.context(h).GPU = gpu
}
func (r *Runtime) CreateUnifiedGPU(_ Context, gpuIDs []int) int {
	if len(gpuIDs) == 0 {
		panic("must unify at least 1 GPU")
	}
	dev := &internal.Device{ID: len(r.devices), Type: internal.DeviceTypeUnifiedGPU, UnifiedGPUIDs: slices.Clone(gpuIDs),
		MemState: internal.NewDeviceMemoryState(r.config.Log2PageSize, internal.AllocatorType(r.config.Allocator))}
	for _, id := range gpuIDs {
		if id < 1 || id >= len(r.devices) || r.devices[id].Type != internal.DeviceTypeGPU {
			panic("can only unify GPUs")
		}
		dev.ActualGPUs = append(dev.ActualGPUs, r.devices[id])
	}
	r.devices = append(r.devices, dev)
	r.allocator.RegisterDevice(dev)
	return dev.ID
}
func (r *Runtime) CreateCommandQueue(h Context) CommandQueue {
	gpu := r.context(h).GPU
	r.state.Queues = append(r.state.Queues, queueData{Context: h, GPU: gpu})
	return CommandQueue(len(r.state.Queues))
}

// AllocateMemory allocates size bytes on the GPU that the context has
// selected and records the allocation as size bytes. An allocation smaller
// than a page shares a page with the other small allocations of its address
// space on that device, at an offset that is a multiple of the slot size: 256
// bytes, or the largest cache line of the GPUs when that is larger. A larger
// one has as many whole pages as its size needs, to itself: the slack of its
// last page is lent to no other allocation and belongs to none. Those pages
// are what Distribute spreads when it is given the whole allocation. With
// pages no larger than a slot, or on a device whose frames do not start
// cache lines, every allocation has whole pages of its own.
func (r *Runtime) AllocateMemory(h Context, size uint64) Ptr {
	c := r.context(h)
	if r.shares(size, c.GPU) {
		return r.allocateSmall(c, c.GPU, size)
	}
	return r.allocateWhole(c, c.GPU, size)
}

// allocateSmall gives a context an object in a shared page of a device.
func (r *Runtime) allocateSmall(c *contextData, device int, size uint64) Ptr {
	ptr, dirty := r.allocateObject(c.PID, device, size)
	c.Buffers = append(c.Buffers, buffer{Address: ptr, Size: size, Dirty: dirty})
	return ptr
}

// allocateWhole gives a context whole pages of a device for size bytes.
func (r *Runtime) allocateWhole(c *contextData, device int, size uint64) Ptr {
	ptr := Ptr(r.allocator.Allocate(c.PID, size, device))
	r.recordMappingChanges(c.PID, uint64(ptr), size, nil, true)
	c.Buffers = append(c.Buffers, buffer{Address: ptr, Size: size, Dirty: r.recycles(c.PID, ptr, size)})
	return ptr
}

// AllocateUnifiedMemory allocates whole pages that migrate between GPUs,
// starting on GPU 1. No other allocation shares them.
func (r *Runtime) AllocateUnifiedMemory(h Context, size uint64) Ptr {
	c := r.context(h)
	ptr := Ptr(r.allocator.AllocateUnified(c.PID, size))
	r.recordMappingChanges(c.PID, uint64(ptr), size, nil, true)
	c.Buffers = append(c.Buffers, buffer{Address: ptr, Size: size, Dirty: r.recycles(c.PID, ptr, size)})
	return ptr
}

// recycles reports whether a range of an address space, whose pages the
// allocator has just given their physical pages, got a page that was freed
// before. The caches of a GPU can still hold lines of a recycled page, as
// dirty as its last user left them, and a host copy writes memory around the
// caches. A new allocation in such a page is therefore born dirty, so Driver
// flushes the caches before a copy into it, exactly as it does for a buffer
// that a kernel has written.
func (r *Runtime) recycles(pid vm.PID, ptr Ptr, size uint64) bool {
	recycled := false
	pageSize := uint64(1) << r.config.Log2PageSize
	for offset := uint64(0); offset < size; offset += pageSize {
		page, ok := r.pageTable.Find(pid, uint64(ptr)+offset)
		if ok && r.takeFrame(page.PAddr) {
			recycled = true
		}
	}
	return recycled
}

// takeFrame reports whether a physical page that a device has just handed
// out is one that FreeMemory returned, and forgets that it was freed: it is
// in use again.
func (r *Runtime) takeFrame(pAddr uint64) bool {
	recycled := r.state.FreedFrames[pAddr]
	delete(r.state.FreedFrames, pAddr)
	return recycled
}

// recordFreedFrames records the physical pages that a range of an address
// space returns to the GPUs when it is freed: the pages that it maps now.
// The pages that it had before a migration or a remap are not returned.
func (r *Runtime) recordFreedFrames(pid vm.PID, ptr Ptr, size uint64) {
	pageSize := uint64(1) << r.config.Log2PageSize
	for offset := uint64(0); offset < size; offset += pageSize {
		page, ok := r.pageTable.Find(pid, uint64(ptr)+offset)
		if !ok || r.devices[r.DeviceIDByPAddr(page.PAddr)].Type != internal.DeviceTypeGPU {
			continue
		}
		if r.state.FreedFrames == nil {
			r.state.FreedFrames = make(map[uint64]bool)
		}
		r.state.FreedFrames[page.PAddr] = true
	}
}

// FreeMemory releases storage immediately. Call only after the batch using it
// has globally completed. Deferred benchmark frees belong to its continuation.
// An allocation that shares a page leaves the other allocations of the page
// in place; the page returns to its device with the last of them.
func (r *Runtime) FreeMemory(h Context, ptr Ptr) error {
	c := r.context(h)
	for i := range c.Buffers {
		b := &c.Buffers[i]
		if b.Address != ptr {
			continue
		}
		if _, shared := r.objectPageAt(c.PID, uint64(ptr)); shared {
			r.freeObject(c.PID, ptr, b.Size, b.Dirty)
		} else {
			r.recordFreedFrames(c.PID, ptr, b.Size)
			r.recordMappingChanges(c.PID, uint64(ptr), b.Size, r.mappingSnapshot(c.PID, uint64(ptr), b.Size), false)
			r.allocator.Free(c.PID, uint64(ptr), b.Size)
		}
		c.Buffers = append(c.Buffers[:i], c.Buffers[i+1:]...)
		return nil
	}
	return fmt.Errorf("runtime: unknown allocation %d", ptr)
}

// Remap places whole pages of one allocation of the address space on a
// device. It is a placement operation: every page of the range gets a new
// frame of the device, and nothing is copied, so whatever the pages held is
// not there afterwards. Place a buffer before uploading its contents, as the
// benchmarks do. The range must start at a page, be a whole number of pages,
// and lie within the recorded size of one allocation, so that it is never in
// a page that small allocations share and never reaches into the slack of
// the last page of an allocation: the slack is not part of the allocation,
// even though no other allocation is in it. Remap panics before it changes
// anything otherwise.
func (r *Runtime) Remap(h Context, addr, size uint64, device int) {
	c := r.context(h)
	r.mustMovePages(c.PID, "Remap", addr, size)
	before := r.mappingSnapshot(c.PID, addr, size)
	r.allocator.Remap(c.PID, addr, size, device)
	r.recordMappingChanges(c.PID, addr, size, before, true)
	r.remapped(c.PID, addr, size)
}

// Distribute spreads the pages of one allocation over GPUs, in page order,
// and returns the bytes that each GPU has afterwards, in whole pages. Like
// Remap it is a placement operation: each page it places gets a new frame
// and nothing is copied, so distribute a buffer before uploading its
// contents, as the benchmarks do. Given a whole allocation, its address and
// its recorded size, it places every page the allocation has, including a
// last page that the size fills only in part: the pages are the allocation's
// alone. An allocation whose recorded size is smaller than a page is left
// where it is, whatever range is given for it and whether it shares its page
// or, like a small unified allocation, has it to itself: nothing changes, for
// it or for its neighbors, and the result names its bytes on the GPU that
// has it and nothing on the others. Any other range must be page aligned, a
// positive whole number of pages and within the recorded size of one
// allocation, through any context of its address space, and is checked as
// for Remap before anything changes. With one GPU nothing changes, and the
// result is the size given.
func (r *Runtime) Distribute(h Context, addr Ptr, size uint64, gpus []int) []uint64 {
	c := r.context(h)
	owner := r.allocationAt(c.PID, uint64(addr))
	if owner != nil && owner.Size < r.pageSize() {
		return r.bytesOn(c.PID, owner, gpus)
	}
	extent := size
	if owner != nil && addr == owner.Address && size == owner.Size {
		extent = r.pageExtent(size)
	} else {
		r.mustMovePages(c.PID, "Distribute", uint64(addr), size)
	}
	if len(gpus) == 1 {
		return []uint64{size}
	}
	d := distributorImpl{memAllocator: r.allocator, pageSizeAsPowerOf2: r.config.Log2PageSize}
	before := r.mappingSnapshot(c.PID, uint64(addr), extent)
	sizes := d.Distribute(c, uint64(addr), size, gpus)
	r.recordMappingChanges(c.PID, uint64(addr), extent, before, true)
	r.remapped(c.PID, uint64(addr), extent)
	return sizes
}

// remapped takes in that a range of an address space has moved to other
// devices: the allocator has given every page of the range a new physical
// page, and the pages that the range had are not returned. If one of the new
// pages was freed before, the buffers of the range are dirty from now on,
// like a new allocation that recycles a page, whichever context of the
// address space made them.
func (r *Runtime) remapped(pid vm.PID, addr, size uint64) {
	if r.recycles(pid, Ptr(addr), size) {
		r.markRangeDirty(pid, addr, size)
	}
}

// mustMovePages panics unless [addr, addr+size) is a whole number of pages,
// starting at a page, within the recorded size of one allocation of the
// address space. Such a range is in no page that small allocations share and
// in no slack, so moving it moves no other allocation and nothing that the
// allocation did not ask for.
func (r *Runtime) mustMovePages(pid vm.PID, what string, addr, size uint64) {
	pageSize := r.pageSize()
	if size == 0 || size%pageSize != 0 || addr%pageSize != 0 || addr+size < addr {
		panic(fmt.Sprintf("runtime: %s moves whole pages: [%#x, %#x) is not a page-aligned range of %d-byte pages",
			what, addr, addr+size, pageSize))
	}
	if r.rangeOwner(pid, addr, size) != nil {
		return
	}
	if _, shared := r.objectPageAt(pid, addr); shared {
		panic(fmt.Sprintf("runtime: %s cannot move [%#x, %#x): the page is shared by small allocations",
			what, addr, addr+size))
	}
	panic(fmt.Sprintf("runtime: %s cannot move [%#x, %#x): the range is not within the recorded size of one "+
		"allocation of the address space", what, addr, addr+size))
}

// rangeOwner returns the allocation of the address space whose recorded
// size contains the size bytes at addr, or nil. The slack of a last page
// belongs to no allocation. The comparison does not add to addr or to the
// address of an allocation, so a range at the top of the address space does
// not wrap around into an allocation at the bottom.
func (r *Runtime) rangeOwner(pid vm.PID, addr, size uint64) *buffer {
	var owner *buffer
	r.sharedBuffers(pid, func(_ *contextData, b *buffer) {
		start := uint64(b.Address)
		if addr >= start && size <= b.Size && addr-start <= b.Size-size {
			owner = b
		}
	})
	return owner
}

// allocationAt returns the live allocation of the address space that has an
// address, whichever context made it, or nil.
func (r *Runtime) allocationAt(pid vm.PID, addr uint64) *buffer {
	return r.rangeOwner(pid, addr, 1)
}

// bytesOn reports, for each of the GPUs, the bytes of an allocation that
// the GPU has: its size on the GPU whose frame holds it, and on a unified
// GPU that has that GPU as a member; nothing on the others.
func (r *Runtime) bytesOn(pid vm.PID, b *buffer, gpus []int) []uint64 {
	sizes := make([]uint64, len(gpus))
	page, ok := r.pageTable.Find(pid, uint64(b.Address))
	if !ok {
		return sizes
	}
	for i, gpu := range gpus {
		if r.deviceHasFrame(gpu, int(page.DeviceID)) {
			sizes[i] = b.Size
		}
	}
	return sizes
}

func (r *Runtime) deviceHasFrame(device, frameDevice int) bool {
	if device == frameDevice {
		return true
	}
	return device >= 0 && device < len(r.devices) && slices.Contains(r.devices[device].UnifiedGPUIDs, frameDevice)
}
func (r *Runtime) enqueue(q CommandQueue, c Command) CommandID {
	r.state.NextCommand++
	c.ID = r.state.NextCommand
	queue := r.queue(q)
	queue.Pending = append(queue.Pending, c)
	queue.Unfinished++
	return c.ID
}

// EnqueueMemCopyH2D reads CPU storage when the command executes. The caller
// must keep its source allocated and unchanged until the stream completes.
func (r *Runtime) EnqueueMemCopyH2D(q CommandQueue, dst, src Ptr, size int) CommandID {
	if size < 0 {
		panic("runtime: negative copy size")
	}
	return r.enqueueHostCopy(q, Command{Kind: CopyH2D, Dst: dst, Src: src, ByteSize: size})
}

// EnqueueUpload copies a whole host buffer to dst and discards the contents of
// the buffer when the copy completes, so that the simulator does not keep a
// second copy of the data. The buffer stays allocated, which keeps the
// addresses of later allocations, and reads as zero until it is written again.
func (r *Runtime) EnqueueUpload(q CommandQueue, dst Ptr, src HostBuffer) CommandID {
	return r.enqueueHostCopy(q, Command{
		Kind: CopyH2D, Dst: dst, Src: src.Address, ByteSize: src.ByteSize, DiscardSource: true,
	})
}

// EnqueueMemCopyD2H writes CPU storage. Read/reuse/free the destination only
// after completion; Runtime does not track host buffer occupancy.
func (r *Runtime) EnqueueMemCopyD2H(q CommandQueue, dst, src Ptr, size int) CommandID {
	if size < 0 {
		panic("runtime: negative copy size")
	}
	return r.enqueueHostCopy(q, Command{Kind: CopyD2H, Dst: dst, Src: src, ByteSize: size})
}
func (r *Runtime) EnqueueRecordEvent(q CommandQueue) Event {
	e := Event(r.enqueue(q, Command{Kind: RecordEvent}))
	r.state.Events[e] = eventState{}
	return e
}
func (r *Runtime) EventTime(e Event) (timing.VTimeInPicoSec, error) {
	t, ok := r.state.Events[e]
	if !ok || !t.Triggered {
		return 0, fmt.Errorf("runtime: event %d is released or has not triggered", e)
	}
	return t.Time, nil
}

// Unfinished returns a snapshot in queue-registration order, including work
// whose ownership has already moved into Driver.State.
func (r *Runtime) Unfinished() []uint64 {
	out := make([]uint64, len(r.state.Queues))
	for i := range out {
		out[i] = r.state.Queues[i].Unfinished
	}
	return out
}

// TakeCommand transfers the next command to Driver execution state.
func (r *Runtime) TakeCommand(q CommandQueue) (Command, bool) {
	queue := r.queue(q)
	if len(queue.Pending) == 0 {
		return Command{}, false
	}
	c := queue.Pending[0]
	queue.Pending[0] = Command{}
	queue.Pending = queue.Pending[1:]
	return c, true
}

// CompleteCommand releases Driver-owned work and any internal staging allocations.
func (r *Runtime) CompleteCommand(q CommandQueue, c Command, now timing.VTimeInPicoSec) {
	queue := r.queue(q)
	if queue.Unfinished == 0 {
		panic("runtime: duplicate completion")
	}
	if c.Kind == LaunchKernel && r.NumHooks() != 0 {
		r.InvokeHook(hooking.HookCtx{
			Domain: r, Pos: HookPosKernelCompleted,
			Item: KernelCompletion{LaunchID: c.LaunchID, Queue: q, CommandID: c.ID},
		})
	}
	queue.Unfinished--
	if c.Kind == CopyH2D {
		// The first upload of an allocation is recorded under the address of
		// the allocation, which code at an image offset does not start.
		pending := r.context(queue.Context).PendingMetadata
		for allocation, upload := range pending {
			if upload == c.ID {
				delete(pending, allocation)
			}
		}
	}
	if c.DiscardSource {
		r.storagePages(queue.Context, c.Src, uint64(c.ByteSize), func(_, paddr, n uint64) {
			r.storage.Free(paddr, n)
		})
	}
	for _, ptr := range c.Owned {
		if err := r.FreeMemory(queue.Context, ptr); err != nil {
			panic(err)
		}
	}
	if c.Kind == RecordEvent {
		if _, live := r.state.Events[Event(c.ID)]; live {
			r.state.Events[Event(c.ID)] = eventState{Triggered: true, Time: now}
		}
	}
}

// BeginSimulationTrace records the host run's task handle in the shared resource.
// The owner and tracker are borrowed for this call and never retained.
func (r *Runtime) BeginSimulationTrace(tracker *tasks.Tracker, owner tasks.Owner) {
	if r.state.TraceStarted {
		return
	}
	r.state.TraceStarted = true
	if tracker != nil {
		r.state.SimulationTask = tracker.StartTask(owner, tasks.StartInfo{Kind: "Simulation", What: "Simulation"})
	}
}

// EndSimulationTrace completes the host run's trace once all workloads end.
func (r *Runtime) EndSimulationTrace(tracker *tasks.Tracker) {
	if r.state.TraceEnded {
		return
	}
	if tracker != nil && r.state.SimulationTask != 0 {
		tracker.EndTask(r.state.SimulationTask)
	}
	r.state.TraceEnded = true
}

type eventState struct {
	Triggered bool
	Time      timing.VTimeInPicoSec
}

// ReleaseEvent invalidates a handle, including a pending marker. It does not
// cancel stream work. Completion cannot recreate a released timestamp.
func (r *Runtime) ReleaseEvent(e Event) error {
	if _, ok := r.state.Events[e]; !ok {
		return fmt.Errorf("runtime: unknown or released event %d", e)
	}
	delete(r.state.Events, e)
	return nil
}

package runtime

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"reflect"

	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/runtime/internal"
)

// EnqueueLaunchKernel captures code, dispatch dimensions and argument values.
func (r *Runtime) EnqueueLaunchKernel(
	q CommandQueue,
	co *insts.KernelCodeObject,
	grid [3]uint32,
	group [3]uint16,
	args any,
) CommandID {
	return r.enqueue(q, r.prepareDispatch(q, Command{Kind: LaunchKernel}, co, grid, group, args, dispatchOptions{}))
}

// EnqueueLaunchKernelWithReleaseFence stages an ordered AQL dispatch with
// system acquire and the requested release field. Timing platforms decide
// which fence behavior they model. On MI300X, FenceScopeNone is intended for
// diagnostics with store-free kernels. It skips the private-L2 release, so
// dirty writes may remain unpublished to other XCDs until a later release or
// flush.
func (r *Runtime) EnqueueLaunchKernelWithReleaseFence(
	q CommandQueue,
	co *insts.KernelCodeObject,
	grid [3]uint32,
	group [3]uint16,
	args any,
	release kernels.FenceScope,
) CommandID {
	return r.EnqueueLaunchKernelWithFenceScopes(q, co, grid, group, args, kernels.FenceScopeSystem, release)
}

// EnqueueLaunchKernelWithFenceScopes stages an ordered AQL dispatch with
// the requested acquire and release fields. The timing platform determines
// which fence behavior it models.
func (r *Runtime) EnqueueLaunchKernelWithFenceScopes(
	q CommandQueue,
	co *insts.KernelCodeObject,
	grid [3]uint32,
	group [3]uint16,
	args any,
	acquire, release kernels.FenceScope,
) CommandID {
	opts := dispatchOptions{header: kernels.OrderedDispatchHeader(acquire, release)}
	return r.enqueue(q, r.prepareDispatch(q, Command{Kind: LaunchKernel}, co, grid, group, args, opts))
}

// EnqueueLaunchKernelWithSharedImage launches an entry point in a linked image.
// The code object must contain the full image in Data, with the entry given by
// KernelCodeEntryByteOffset. Equal image bytes share a GPU allocation within a
// queue even when the entry point and its metadata differ.
// The AQL header records both fence scopes. The timing platform decides which
// fence effects to model.
func (r *Runtime) EnqueueLaunchKernelWithSharedImage(
	q CommandQueue,
	co *insts.KernelCodeObject,
	grid [3]uint32,
	group [3]uint16,
	args any,
	acquire, release kernels.FenceScope,
) CommandID {
	start := co.KernelCodeEntryByteOffset
	if start >= uint64(len(co.Data)) || start%4 != 0 || uint64(len(co.Data))-start < 4 {
		panic("runtime: invalid shared image kernel entry")
	}
	opts := dispatchOptions{header: kernels.OrderedDispatchHeader(acquire, release), shareImage: true}
	return r.enqueue(q, r.prepareDispatch(q, Command{Kind: LaunchKernel}, co, grid, group, args, opts))
}

type dispatchOptions struct {
	header     uint16
	shareImage bool
}

func (r *Runtime) prepareDispatch(q CommandQueue, cmd Command, co *insts.KernelCodeObject,
	grid [3]uint32, group [3]uint16, args any, opts dispatchOptions) Command {
	if co.KernargSegmentByteSize == 0 && args != nil {
		panic("runtime: zero-argument kernel requires nil arguments")
	}
	queue := r.queue(q)
	// Unified GPU launches rendezvous at the driver. A driver copy also
	// needs the flush and fallback logic of its original command.
	if cmd.Kind == LaunchKernel && r.devices[queue.GPU].Type == internal.DeviceTypeGPU && r.config.AQLSlots > 0 {
		queue.NextPacket++
		cmd.AQLIndex = queue.NextPacket
		if opts.header == 0 {
			opts.header = kernels.OrderedDispatchHeader(kernels.FenceScopeAgent, kernels.FenceScopeAgent)
		}
	}
	h := queue.Context
	ctx := r.context(h)
	gpu := ctx.GPU
	defer func() { r.context(h).GPU = gpu }()
	gpus := []int{queue.GPU}
	if dev := r.devices[queue.GPU]; dev.Type == internal.DeviceTypeUnifiedGPU {
		gpus = append([]int(nil), dev.UnifiedGPUIDs...)
	}
	l, args := r.captureLaunch(&cmd, KernelLaunch{
		LaunchInfo: LaunchInfo{Queue: q, GPU: queue.GPU, Grid: grid, Group: group},
		CodeObject: co, SharedImage: opts.shareImage,
	}, args)
	cmd.Code, cmd.GPUs = insts.CodeObjectSnapshot(l.CodeObject), gpus
	if r.config.CodeAtImageOffset && !l.SharedImage && cmd.Code.Meta.ImageEnd != 0 {
		cmd.Code.Meta.ImageOffset = l.ImageAddress
	} else {
		cmd.Code.Meta.ImageEnd, cmd.Code.Meta.ImageOffset = 0, 0
	}

	image := cmd.Code
	// Dispatch-only geometry must not change upload reuse or placement.
	image.Meta.ImageEnd, image.Meta.ImageOffset = 0, 0
	if l.SharedImage {
		image = insts.CodeObjectValue{Present: true, Data: cmd.Code.Data}
	}
	codeHash := hashCode(image)
	offset := uint64(0)
	if r.config.CodeAtImageOffset && !l.SharedImage {
		offset = l.ImageAddress % r.pageSize()
	}
	for _, device := range gpus {
		ctx.GPU = device
		key := codeKey{Queue: q, PID: ctx.PID, GPU: device, Hash: codeHash}
		code := r.enqueueCodeUpload(key, image, cmd.Code.Data, offset, h)
		if l.FinalizeKernargs != nil {
			l.FinalizeKernargs(l.Kernargs)
			l.FinalizeKernargs = nil
		}
		packet := l.packet(opts.header, code)
		r.stageDispatchPacket(q, &cmd, &l, args, packet)
	}
	return cmd
}

func (l *KernelLaunch) packet(header uint16, code Ptr) kernels.HsaKernelDispatchPacket {
	packet := kernels.HsaKernelDispatchPacket{
		Header:           header,
		GridSizeX:        l.Grid[0],
		GridSizeY:        l.Grid[1],
		GridSizeZ:        l.Grid[2],
		WorkgroupSizeX:   l.Group[0],
		WorkgroupSizeY:   l.Group[1],
		WorkgroupSizeZ:   l.Group[2],
		KernelObject:     uint64(code),
		GroupSegmentSize: l.GroupSegmentSize,
	}
	if header != 0 {
		packet.Setup = 1
		for axis := 1; axis < len(l.Grid); axis++ {
			if l.Grid[axis] > 1 || l.Group[axis] > 1 {
				packet.Setup = uint16(axis + 1)
			}
		}
	}
	return packet
}

func (r *Runtime) stageDispatchPacket(q CommandQueue, cmd *Command, launch *KernelLaunch,
	args any, packet kernels.HsaKernelDispatchPacket) {
	var preload kernels.KernargPreload
	co := launch.CodeObject
	if co.KernargSegmentByteSize > 0 {
		var kernarg Ptr
		kernarg, preload = r.stageKernargs(q, co, args, launch.HostKernargs)
		packet.KernargAddress = uint64(kernarg)
		cmd.Owned = append(cmd.Owned, kernarg)
	}
	var packetAddress Ptr
	if cmd.AQLIndex != 0 {
		packet.CompletionSignal = cmd.AQLIndex
		packetAddress = r.ringSlot(q, cmd.AQLIndex)
		if !r.config.AQLHost {
			r.stageUpload(q, packetAddress, packet)
		}
	} else {
		packetAddress = r.allocateLaunchMetadata(q, uint64(binary.Size(packet)), 0)
		r.stageFirstUpload(q, packetAddress, packet)
		cmd.Owned = append(cmd.Owned, packetAddress)
	}
	cmd.Packets = append(cmd.Packets, kernels.PacketValue{Present: true, Packet: packet, Preload: preload})
	cmd.PacketAddresses = append(cmd.PacketAddresses, packetAddress)
}

// stageKernargs stages the kernarg segment of a launch as the kernel reads
// it. The code object declares the size of its kernarg segment, which has the
// explicit arguments of the kernel and, after them, the hidden arguments that
// the compiler appends and the kernel expects to be zero, such as the global
// offsets of the grid. A Go value for the explicit arguments alone is
// followed by zeros up to the declared size, so that the whole segment is
// written: the kernarg allocation shares a page with earlier allocations and
// can hold their bytes where nothing is written. A Go value that is longer
// than the declared segment is staged whole, so that no byte of it lands
// outside the allocation.
//
// The segment's storage on the GPU and its staging on the host are allocated
// before the segment is built, so that a declared size beyond the simulated
// memory fails as an allocation of the simulation, as it did before, and not
// as an allocation of the host process. The segment is built once, in a
// zeroed buffer of its size. The size is an int from the host buffer on, as
// the sizes of copies are, so a declared size beyond int is refused outright.
func (r *Runtime) stageKernargs(q CommandQueue, co *insts.KernelCodeObject,
	args any, host bool) (Ptr, kernels.KernargPreload) {
	n := binary.Size(args)
	if n < 0 {
		panic("runtime: kernel arguments cannot be encoded")
	}
	size := max(uint64(n), co.KernargSegmentByteSize)
	if size > math.MaxInt {
		panic(fmt.Sprintf("runtime: a kernarg segment of %d bytes cannot be staged", size))
	}
	var dst Ptr
	if !host {
		dst = r.allocateLaunchMetadata(q, size, co.KernargSegmentAlign)
	}
	var staging HostBuffer
	if host && co.KernargSegmentAlign > r.slotSize() {
		h := r.QueueContext(q)
		staging = HostBuffer{Context: h, Address: r.allocateWhole(r.context(h), 0, size), ByteSize: int(size)}
	} else {
		staging = r.AllocateHostBuffer(q, int(size))
	}
	segment := make([]byte, size)
	if _, err := binary.Encode(segment, binary.LittleEndian, args); err != nil {
		panic(fmt.Sprintf("runtime: kernel arguments cannot be encoded: %v", err))
	}
	r.writeBytes(staging.Context, staging.Address, segment)
	if host {
		return staging.Address, preloadKernargs(co, segment)
	}
	r.recordFirstUpload(q, dst, r.stageHostBuffer(q, dst, staging))
	return dst, preloadKernargs(co, segment)
}

// Model the CP's register copy from the same private launch segment as
// the upload, including hidden arguments and resolved local pointers.
func preloadKernargs(co *insts.KernelCodeObject, segment []byte) kernels.KernargPreload {
	const minCodeBytes = insts.KernargPrologueBytes + 4
	var out kernels.KernargPreload
	offset, size := int(co.KernargPreloadOffset)*4, int(co.KernargPreloadLength)*4
	if co.Version != insts.CodeObjectV5 || size == 0 || size > len(out.Data) ||
		offset+size > len(segment) || uint64(offset+size) > co.KernargSegmentByteSize ||
		(co.Symbol != nil && co.Symbol.Size < minCodeBytes) ||
		co.KernelCodeEntryByteOffset > uint64(len(co.Data)) ||
		uint64(len(co.Data))-co.KernelCodeEntryByteOffset < minCodeBytes {
		return out
	}
	out.Dwords = co.KernargPreloadLength
	copy(out.Data[:], segment[offset:offset+size])
	return out
}

// allocateLaunchMetadata allocates a private kernarg or packet allocation of
// size bytes, aligned as the kernel requires. The launch owns the allocation
// and releases it when it completes; the code of a kernel stays cached for
// the next launch.
//
// A slot gives the alignment that kernels ordinarily require, 256 bytes or
// the cache line. A code object that requires more of its kernarg segment,
// which it may, up to a page, gets whole pages of its own for it: page
// aligned, as every allocation was before pages were shared. An alignment
// beyond a page was never guaranteed and is not now.
func (r *Runtime) allocateLaunchMetadata(q CommandQueue, size, align uint64) Ptr {
	h := r.QueueContext(q)
	if align > r.slotSize() {
		c := r.context(h)
		return r.allocateWhole(c, c.GPU, size)
	}
	return r.AllocateMemory(h, size)
}

// stageFirstUpload queues the write that initializes a new Runtime-owned
// allocation. The kernels that run before that write cannot have accessed the
// allocation, so they do not make it dirty.
func (r *Runtime) stageFirstUpload(q CommandQueue, dst Ptr, data any) {
	r.recordFirstUpload(q, dst, r.stageUpload(q, dst, data))
}

// recordFirstUpload notes the queued write that initializes a Runtime-owned
// allocation, so that it is not taken for dirty before the write.
func (r *Runtime) recordFirstUpload(q CommandQueue, dst Ptr, upload CommandID) {
	ctx := r.context(r.QueueContext(q))
	if ctx.PendingMetadata == nil {
		ctx.PendingMetadata = make(map[Ptr]CommandID)
	}
	ctx.PendingMetadata[dst] = upload
}

func (r *Runtime) enqueueCodeUpload(
	key codeKey, snapshot insts.CodeObjectValue, data []byte, offset uint64, ctx Context,
) Ptr {
	if r.codeIndex == nil {
		r.rebuildCodeIndex()
	}
	for _, index := range r.codeIndex[key] {
		entry := r.state.Codes[index]
		if uint64(entry.Address)%r.pageSize() == offset && reflect.DeepEqual(entry.Code, snapshot) {
			return entry.Address
		}
	}
	// The code has whole pages of its own, whatever its size, as it always
	// had: the emulator reads eight bytes at every instruction, the last one
	// included, and the timing fetch of a V2 or V3 kernel reads up to 256
	// bytes past the code, so code packed before another allocation or in
	// the last slot of a shared page would be read past. In its own pages the
	// code starts the first page, and those reads stay in the slack of its
	// last page unless the code fills it to within the read-ahead, a limit of
	// the fetch paths that predates the shared pages. With an image offset
	// the code starts that far into its first page instead.
	c := r.context(ctx)
	allocation := r.allocateWhole(c, c.GPU, offset+uint64(len(data)))
	address := allocation + Ptr(offset)
	r.codeIndex[key] = append(r.codeIndex[key], len(r.state.Codes))
	r.state.Codes = append(r.state.Codes, codeAddress{key.Queue, key.PID, key.GPU, snapshot, address})
	r.recordFirstUpload(key.Queue, allocation, r.stageUpload(key.Queue, address, data))
	return address
}

func prepareLocalMemory(co *insts.KernelCodeObject, args any, packet *kernels.HsaKernelDispatchPacket) any {
	value := reflect.ValueOf(args)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		panic("runtime: kernel arguments must be a non-nil pointer")
	}
	captured := reflect.New(value.Elem().Type())
	captured.Elem().Set(value.Elem())
	lds := co.GroupSegmentByteSize
	if captured.Elem().Kind() == reflect.Struct {
		fields := captured.Elem()
		for i := 0; i < fields.NumField(); i++ {
			field := fields.Field(i)
			if field.Type() == reflect.TypeFor[LocalPtr]() && field.CanSet() {
				size := uint32(field.Uint())
				field.SetUint(uint64(lds))
				lds += size
			}
		}
	}
	packet.GroupSegmentSize = lds
	return captured.Interface()
}

type codeKey struct {
	Queue CommandQueue
	PID   vm.PID
	GPU   int
	Hash  [32]byte
}

func hashCode(code insts.CodeObjectValue) [32]byte {
	//nolint:musttag // Hash the complete canonical value; this is not an external JSON schema.
	data, err := json.Marshal(code)
	if err != nil {
		panic(err)
	}
	return sha256.Sum256(data)
}
func (r *Runtime) rebuildCodeIndex() {
	r.codeIndex = make(map[codeKey][]int)
	for i, c := range r.state.Codes {
		key := codeKey{c.Queue, c.PID, c.GPU, hashCode(c.Code)}
		r.codeIndex[key] = append(r.codeIndex[key], i)
	}
}

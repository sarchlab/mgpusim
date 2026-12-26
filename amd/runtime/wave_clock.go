package runtime

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/kernels"
	"github.com/sarchlab/mgpusim/v5/amd/runtime/internal"
)

// NextWaveClockSource reports whether the next instrumented launch uses
// this embedded ELF. The normal launch path still checks the full identity.
func (r *Runtime) NextWaveClockSource(elf []byte) bool {
	clock := &r.state.Clock
	return clock.Next < len(clock.Launches) &&
		clock.Launches[clock.Next].Source == fmt.Sprintf("%x", sha256.Sum256(elf))
}

// WaveClockSample contains the unmodified hardware clock readings for one
// wave in the manifest. Ordinals are one-based and grid indices zero-based.
type WaveClockSample struct {
	Ordinal, X, Y, Z, Wave int
	BeginTick, EndTick     uint64
}

// SetWaveClockObserver streams samples as the runtime reads the completed
// launch buffer. The sink is external to simulated and checkpointed state.
func (r *Runtime) SetWaveClockObserver(observe func(WaveClockSample)) {
	r.waveObserver = observe
}

func (t waveTrailer) sample(ordinal int, index, begin, end uint64) WaveClockSample {
	group := int(index) / int(t.WavesPerGroup)
	return WaveClockSample{
		Ordinal: ordinal, X: group % int(t.GroupsX), Y: group % int(t.GroupsXY) / int(t.GroupsX),
		Z: group / int(t.GroupsXY), Wave: int(index) % int(t.WavesPerGroup),
		BeginTick: begin, EndTick: end,
	}
}

// waveTrailer is the 32-byte little-endian trailer in wave-clock-v1.
// A probe writes one pair of uint64 ticks for each wave of each workgroup.
type waveTrailer struct {
	Output                                                     uint64
	GroupsX, GroupsXY, WavesPerGroup, LocalX, LocalXY, Padding uint32
}

func (l waveLaunch) layout() (waveTrailer, int, error) {
	const maxWaves = (2 << 30) / 16
	var t waveTrailer
	if len(l.Grid) != 3 || len(l.Group) != 3 {
		return t, 0, fmt.Errorf("expected three grid and workgroup dimensions")
	}
	groups, threads := uint64(1), uint64(1)
	for i, size := range l.Group {
		if size == 0 || l.Grid[i] == 0 || l.Grid[i]%uint32(size) != 0 {
			return t, 0, fmt.Errorf("invalid or non-uniform dispatch grid")
		}
		groups *= uint64(l.Grid[i]) / uint64(size)
		threads *= uint64(size)
		if groups > maxWaves || threads > 1024 {
			return t, 0, fmt.Errorf("excessive dispatch grid")
		}
		if i == 0 {
			t.GroupsX, t.LocalX = uint32(groups), uint32(threads)
		} else if i == 1 {
			t.GroupsXY, t.LocalXY = uint32(groups), uint32(threads)
		}
	}
	t.WavesPerGroup = uint32((threads + 63) / 64)
	waves := groups * uint64(t.WavesPerGroup)
	if waves > maxWaves {
		return t, 0, fmt.Errorf("wave records exceed 2 GiB")
	}
	return t, int(waves * 16), nil
}

func (rt *Runtime) bindWaveClock(
	gpu int, original *insts.KernelCodeObject, grid [3]uint32, group [3]uint16, shared bool,
) (*insts.KernelCodeObject, int) {
	if rt.devices[gpu].Type != internal.DeviceTypeGPU {
		panic("wave clock requires a physical GPU")
	}
	r := &rt.state.Clock
	n := r.Next + 1
	if n > len(r.Launches) {
		panic(fmt.Sprintf("wave clock: unexpected launch %d", n))
	}
	l := r.Launches[r.Next]
	if original.Symbol == nil || original.Symbol.Name != l.Kernel ||
		!slices.Equal(grid[:], l.Grid) || !slices.Equal(group[:], l.Group) {
		got := "<no symbol>"
		if original.Symbol != nil {
			got = original.Symbol.Name
		}
		panic(fmt.Sprintf("wave clock launch %d: got %s %v/%v, expected %s %v/%v",
			n, got, grid, group, l.Kernel, l.Grid, l.Group))
	}
	if original.SourceSHA256 == [32]byte{} {
		panic(fmt.Sprintf("wave clock launch %d (%s): missing embedded ELF identity", n, l.Kernel))
	}
	if fmt.Sprintf("%x", original.SourceSHA256) != l.Source {
		panic(fmt.Sprintf("wave clock launch %d (%s): embedded ELF SHA-256 %x differs from archive source %s",
			n, l.Kernel, original.SourceSHA256, l.Source))
	}
	image := r.Images[l.Object]
	co := image.Code.Restore()
	if !original.LinkedReadOnlyData && !shared && original.KernelCodeEntryByteOffset != 0 {
		panic(fmt.Sprintf("wave clock launch %d (%s): unsupported source image with linked data", n, l.Kernel))
	}
	if original.LinkedReadOnlyData || len(image.ReadOnly.Symbols) != 0 {
		if err := image.ReadOnly.Initialize(co, original); err != nil {
			panic(fmt.Sprintf("wave clock launch %d (%s): %v", n, l.Kernel, err))
		}
	}
	if original.KernargSegmentByteSize != image.OriginalSize ||
		original.GroupSegmentByteSize < co.GroupSegmentByteSize ||
		original.PrivateSegmentByteSize != co.PrivateSegmentByteSize {
		panic(fmt.Sprintf("wave clock launch %d (%s): source ABI or resource mismatch", n, l.Kernel))
	}
	// A workload can reserve dynamic LDS in the launch metadata before
	// LocalPtr fields add their bytes. stageClock checks the final total.
	co.GroupSegmentByteSize = original.GroupSegmentByteSize
	r.Next++
	return co, n
}

func (r *Runtime) stageClock(q CommandQueue, cmd *Command, co *insts.KernelCodeObject,
	args any, packet *kernels.HsaKernelDispatchPacket,
) kernels.KernargPreload {
	clock := &r.state.Clock
	l := clock.Launches[cmd.ClockOrdinal-1]
	image := clock.Images[l.Object]
	t, size, err := l.layout()
	if err != nil {
		panic(err)
	}
	segment := make([]byte, co.KernargSegmentByteSize)
	if args != nil {
		captured := prepareLocalMemory(co, args, packet)
		if _, err := binary.Encode(segment[:image.CopySize], binary.LittleEndian, captured); err != nil {
			panic(fmt.Sprintf("wave clock launch %d: arguments do not fit %d bytes: %v",
				cmd.ClockOrdinal, image.CopySize, err))
		}
	} else if image.CopySize != 0 {
		panic(fmt.Sprintf("wave clock launch %d: missing original arguments", cmd.ClockOrdinal))
	}
	if packet.GroupSegmentSize != l.Local {
		panic(fmt.Sprintf("wave clock launch %d: group segment %d, expected %d",
			cmd.ClockOrdinal, packet.GroupSegmentSize, l.Local))
	}
	output := r.allocateWaveLog(q, size, l.LogStorage)
	t.Output = uint64(output.Address)
	cmd.ClockOutput = output
	if _, err := binary.Encode(segment[image.TrailerOffset:], binary.LittleEndian, t); err != nil {
		panic(err)
	}
	ptr, preload := r.stageClockArgs(q, l.Storage, co, segment)
	packet.KernargAddress = uint64(ptr)
	cmd.Owned = append(cmd.Owned, ptr, output.Address)
	return preload
}

// allocateWaveLog reserves disjoint storage before submission. A new range
// can be cleared directly. Recycled GPU pages may still have cached lines,
// so clear those with the same coherent internal upload as launch metadata.
func (r *Runtime) allocateWaveLog(q CommandQueue, size int, storage string) WaveClockBuffer {
	ctx := r.QueueContext(q)
	out := WaveClockBuffer{Context: ctx, ByteSize: size}
	switch storage {
	case gpuWaveLog:
		// prepareDispatch selected the physical queue GPU for this packet.
		out.Address = r.AllocateMemory(ctx, uint64(size))
		out.GPU = true
		if r.NeedsFlush(ctx, out.Address, uint64(size)) {
			staging := r.AllocateHostBuffer(q, size)
			r.clearWaveLog(ctx, staging.Address, size)
			r.recordFirstUpload(q, out.Address, r.stageHostBuffer(q, out.Address, staging))
			return out
		}
	case "":
		out.Address = r.AllocateHostBuffer(q, size).Address
	default:
		panic("wave clock: unsupported log storage")
	}
	r.clearWaveLog(ctx, out.Address, size)
	return out
}

func (r *Runtime) clearWaveLog(ctx Context, address Ptr, size int) {
	zero := make([]byte, min(uint64(size), r.pageSize()))
	r.storagePages(ctx, address, uint64(size), func(_, paddr, n uint64) {
		r.storage.Write(paddr, zero[:n])
	})
}

func (r *Runtime) stageClockArgs(q CommandQueue, storage string,
	co *insts.KernelCodeObject, segment []byte,
) (Ptr, kernels.KernargPreload) {
	if strings.HasPrefix(storage, "gpu-") {
		return r.stageKernargs(q, co, segment)
	}
	ctx := r.QueueContext(q)
	var ptr Ptr
	if co.KernargSegmentAlign > r.slotSize() {
		ptr = r.allocateWhole(r.context(ctx), 0, uint64(len(segment)))
	} else {
		ptr = r.AllocateHostBuffer(q, len(segment)).Address
	}
	r.writeBytes(ctx, ptr, segment)
	return ptr, preloadKernargs(co, segment)
}

func (r *Runtime) completeWaveClock(cmd Command) {
	out := cmd.ClockOutput
	first, last := uint64(math.MaxUint64), uint64(0)
	if out.ByteSize == 0 || out.ByteSize%16 != 0 || r.state.Clock.Durations[cmd.ClockOrdinal-1] != 0 {
		panic(fmt.Sprintf("wave clock launch %d: missing or duplicate output", cmd.ClockOrdinal))
	}
	var layout waveTrailer
	if r.waveObserver != nil {
		var err error
		layout, _, err = r.state.Clock.Launches[cmd.ClockOrdinal-1].layout()
		if err != nil {
			panic(err)
		}
	}
	// CDNA dispatch completion publishes the log through the private L2s
	// and write-through MALL before the driver releases this allocation.
	r.storagePages(out.Context, out.Address, uint64(out.ByteSize), func(offset, paddr, size uint64) {
		page := r.storage.Read(paddr, size)
		for i := uint64(0); i < size; i += 16 {
			begin := binary.LittleEndian.Uint64(page[i:])
			end := binary.LittleEndian.Uint64(page[i+8:])
			if begin == 0 || end < begin {
				panic(fmt.Sprintf("wave clock launch %d: missing or invalid wave %d (%d..%d)",
					cmd.ClockOrdinal, (offset+i)/16, begin, end))
			}
			if r.waveObserver != nil {
				r.waveObserver(layout.sample(cmd.ClockOrdinal, (offset+i)/16, begin, end))
			}
			first, last = min(first, begin), max(last, end)
		}
	})
	if last <= first || last > math.MaxUint64/10 {
		panic(fmt.Sprintf("wave clock launch %d: invalid interval %d..%d", cmd.ClockOrdinal, first, last))
	}
	r.state.Clock.Durations[cmd.ClockOrdinal-1] = (last - first) * 10
}

// WaveClockReport returns one duration per physical launch in submission
// order. It never substitutes CP timing or returns a partial collection.
func (r *Runtime) WaveClockReport() ([]byte, error) {
	clock := &r.state.Clock
	if clock.Next == 0 || clock.Next != len(clock.Launches) {
		return nil, fmt.Errorf("wave clock: submitted %d launches, expected %d", clock.Next, len(clock.Launches))
	}
	type result struct {
		waveLaunch
		Ordinal  int    `json:"ordinal"`
		Duration uint64 `json:"duration_ns"`
	}
	rows := make([]result, clock.Next)
	for i, ns := range clock.Durations {
		if ns == 0 {
			return nil, fmt.Errorf("wave clock: incomplete launch %d", i+1)
		}
		rows[i] = result{clock.Launches[i], i + 1, ns}
	}
	// A deferred sample cleanup can run after a verification error.
	// The runner ends the trace only after all final host steps succeed.
	if !r.state.TraceEnded {
		return nil, fmt.Errorf("wave clock: host workload has not completed")
	}
	return json.Marshal(struct {
		ABI      string   `json:"abi"`
		Arch     string   `json:"arch"`
		Launches []result `json:"launches"`
	}{waveABI, clock.Arch, rows})
}

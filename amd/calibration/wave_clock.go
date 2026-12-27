package calibration

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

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

func (r *waveReplay) bindWaveClock(
	original *insts.KernelCodeObject, grid [3]uint32, group [3]uint16, shared bool,
) (*insts.KernelCodeObject, int) {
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
		if err := initializeClockImage(image.ReadOnly, co, original); err != nil {
			panic(fmt.Sprintf("wave clock launch %d (%s): %v", n, l.Kernel, err))
		}
	}
	if original.KernargSegmentByteSize != image.OriginalSize ||
		original.GroupSegmentByteSize < co.GroupSegmentByteSize ||
		original.PrivateSegmentByteSize != co.PrivateSegmentByteSize {
		panic(fmt.Sprintf("wave clock launch %d (%s): source ABI or resource mismatch", n, l.Kernel))
	}
	// A workload can reserve dynamic LDS in the launch metadata before
	// LocalPtr fields add their bytes. The launch hook checks the final total.
	co.GroupSegmentByteSize = original.GroupSegmentByteSize
	r.Next++
	return co, n
}

func (r *waveReplay) prepare(rt *runtime.Runtime, launch *runtime.KernelLaunch) {
	if launch.GPU > rt.GetNumGPUs() {
		panic("wave clock requires a physical GPU")
	}
	if launch.LaunchID != r.Next+1 {
		panic(fmt.Sprintf("wave clock: out-of-sequence launch %d", launch.LaunchID))
	}
	co, n := r.bindWaveClock(launch.CodeObject, launch.Grid, launch.Group, launch.SharedImage)
	l := r.Launches[n-1]
	image := r.Images[l.Object]
	t, size, err := l.layout()
	if err != nil {
		panic(err)
	}
	if uint64(len(launch.Kernargs)) > image.CopySize {
		panic(fmt.Sprintf("wave clock launch %d: arguments do not fit %d bytes", n, image.CopySize))
	}
	if launch.Kernargs == nil && image.CopySize != 0 {
		panic(fmt.Sprintf("wave clock launch %d: missing original arguments", n))
	}
	if launch.GroupSegmentSize != l.Local {
		panic(fmt.Sprintf("wave clock launch %d: group segment %d, expected %d",
			n, launch.GroupSegmentSize, l.Local))
	}
	segment := make([]byte, co.KernargSegmentByteSize)
	copy(segment, launch.Kernargs)
	gpu := l.LogStorage == gpuWaveLog
	// Reserve the log after the image, preserving the simulated allocation
	// order and the corresponding cache and translation addresses.
	q := launch.Queue
	launch.FinalizeKernargs = func(args []byte) {
		ptr := rt.AllocateZeroedBuffer(q, size, !gpu)
		r.Pending[n] = waveBuffer{Queue: q, Address: ptr, ByteSize: size}
		t.Output = uint64(ptr)
		if _, err := binary.Encode(args[image.TrailerOffset:], binary.LittleEndian, t); err != nil {
			panic(err)
		}
	}
	launch.CodeObject = co
	launch.SharedImage = false // Each archive image instruments only its selected entry.
	launch.ImageAddress = co.Symbol.Value - co.KernelCodeEntryByteOffset
	launch.HostKernargs = !strings.HasPrefix(l.Storage, "gpu-")
	launch.Kernargs = segment
	launch.TrailingRelease = gpu
}

type waveBuffer struct {
	Queue    runtime.CommandQueue
	Address  runtime.Ptr
	ByteSize int
}

type waveSpan struct {
	BeginTick, EndTick uint64
}

func (r *waveHook) complete(rt *runtime.Runtime, done runtime.KernelCompletion) {
	id := done.LaunchID
	out, ok := r.Pending[id]
	if !ok || done.Queue != out.Queue || out.ByteSize == 0 || out.ByteSize%16 != 0 {
		panic(fmt.Sprintf("wave clock launch %d: missing or duplicate output", id))
	}
	var layout waveTrailer
	if r.samples != nil {
		var err error
		layout, _, err = r.Launches[id-1].layout()
		if err != nil {
			panic(err)
		}
	}
	first, last := uint64(math.MaxUint64), uint64(0)
	ctx := rt.QueueContext(out.Queue)
	rt.InspectMemory(ctx, out.Address, uint64(out.ByteSize), func(offset uint64, page []byte) {
		for i := 0; i < len(page); i += 16 {
			begin := binary.LittleEndian.Uint64(page[i:])
			end := binary.LittleEndian.Uint64(page[i+8:])
			if begin == 0 || end < begin {
				panic(fmt.Sprintf("wave clock launch %d: missing or invalid wave %d (%d..%d)",
					id, (offset+uint64(i))/16, begin, end))
			}
			if r.samples != nil {
				sample := layout.sample(id, (offset+uint64(i))/16, begin, end)
				r.samples.InsertData(waveSampleTable, sample)
			}
			first, last = min(first, begin), max(last, end)
		}
	})
	if last <= first || last > math.MaxUint64/10 {
		panic(fmt.Sprintf("wave clock launch %d: invalid interval %d..%d", id, first, last))
	}
	if err := rt.FreeMemory(ctx, out.Address); err != nil {
		panic(err)
	}
	delete(r.Pending, id)
	r.Spans[id-1] = waveSpan{first, last}
}

// Package stridedaccess measures repeated indexed buffer and global loads on gfx942.
// Page sweeps can share read-only input across multiple work-groups.
package stridedaccess

import (
	"fmt"
	"log"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	"github.com/sarchlab/mgpusim/v5/amd/insts"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

const (
	waveSize  = 64
	maxStride = 256

	loadBytes           = 4
	DefaultReadsPerLane = 512
	kernelName          = "strided_access"
)

type kernelArgs struct {
	Input, Output gpuruntime.Ptr
	Stride, Reads uint32
}

// Benchmark launches and optionally verifies strided_access.
type Benchmark struct {
	*State
	benchmarks.Checkpoint[State]
	rt *gpuruntime.Runtime
}

// NewBenchmark returns a benchmark with the hardware sample's defaults.
func NewBenchmark(rt *gpuruntime.Runtime) *Benchmark {
	state := &State{
		Context: rt.Init(), NumBlocks: 1, WaveLayout: "shared", Sweep: "bytes",
		LoadMode: "global", NumWaves: 1, LaneStrideBytes: 4, ReadsPerLane: DefaultReadsPerLane,
	}
	return &Benchmark{State: state, Checkpoint: benchmarks.NewCheckpoint(state, nil), rt: rt}
}

// CheckParameters validates the gfx942 strided access benchmark parameters.
func CheckParameters(waves, stride, reads int, mode string, cache, address bool) error {
	return (&State{
		NumBlocks: 1, Sweep: "bytes", WaveLayout: "shared",
		NumWaves: waves, LaneStrideBytes: stride, ReadsPerLane: reads,
		LoadMode: mode, CacheSwizzle: cache, AddressSwizzle: address,
	}).Validate()
}

func (s *State) checkAccess() error {
	waves, stride, reads, mode := s.NumWaves, s.LaneStrideBytes, s.ReadsPerLane, s.LoadMode
	switch waves {
	case 1, 2, 4, 8, 16:
	default:
		return fmt.Errorf("num-waves must be 1, 2, 4, 8, or 16; got %d", waves)
	}
	if mode != "global" && mode != "buffer" {
		return fmt.Errorf("unknown load mode %q", mode)
	}
	if mode == "global" && (s.CacheSwizzle || s.AddressSwizzle) {
		return fmt.Errorf("swizzle controls require buffer mode")
	}
	lineStride := mode == "global" && stride >= 128 && stride <= 256*128 && stride%128 == 0
	if s.Sweep == "page" {
		if mode != "global" || stride < 192<<10 || stride > 2<<20 || stride%128 != 0 || (reads != 64 && reads != 512) {
			return fmt.Errorf("page sweep requires global loads, 128-byte-aligned stride " +
				"from 192 KiB to 2 MiB and 64 or 512 reads")
		}
		return nil
	}
	if !smallStride(stride) && !largeStride(stride) && !lineStride {
		return fmt.Errorf("unsupported lane-stride-bytes: %d", stride)
	}
	switch reads {
	case 1, 8, 64, 512:
	default:
		return fmt.Errorf("reads-per-lane must be 1, 8, 64, or 512; got %d", reads)
	}
	return nil
}

func smallStride(stride int) bool {
	return stride >= 0 && stride <= maxStride && stride%loadBytes == 0
}

func largeStride(stride int) bool {
	switch stride {
	case 1024, 2048, 4096, 16384, 524288:
		return true
	default:
		return false
	}
}

// Validate checks the complete layout before allocating memory.
func (s *State) Validate() error {
	if err := s.Layout.Validate(s.Sweep, s.NumWaves, s.LaneStrideBytes, s.WaveLayout, s.NonTemporal); err != nil {
		return err
	}
	switch s.Sweep {
	case "tile":
		if s.NumBlocks != 1 || s.LoadMode != "global" {
			return fmt.Errorf("tile reads require one block and global mode")
		}
	case "bytes":
		if s.NumBlocks != 1 || s.WaveLayout != "shared" {
			return fmt.Errorf("ordinary scans require one block and shared waves")
		}
	case "page":
		if s.WaveLayout != "private" {
			return fmt.Errorf("page sweep requires private waves")
		}
		switch s.NumBlocks {
		case 1, 8, 16, 32, 64, 128, 304:
		default:
			return fmt.Errorf("unsupported page block count %d", s.NumBlocks)
		}
	default:
		return fmt.Errorf("unsupported sweep %q", s.Sweep)
	}
	return s.checkAccess()
}

// SelectGPU selects the GPU on which to launch the benchmark.
func (b *Benchmark) SelectGPU(ids []int) { b.GPUs = ids }

// SetUnifiedMemory selects unified memory for the input and output.
func (b *Benchmark) SetUnifiedMemory() { b.UseUnifiedMemory = true }

func inputAt(i int) uint32 { return 0x9e3779b9 ^ uint32(i/4) }

func (b *Benchmark) groupSize() int { return waveSize * b.NumWaves }
func (b *Benchmark) threads() int   { return b.groupSize() * b.NumBlocks }

func (b *Benchmark) allocate(size uint64) gpuruntime.Ptr {
	if b.UseUnifiedMemory {
		return b.rt.AllocateUnifiedMemory(b.Context, size)
	}
	return b.rt.AllocateMemory(b.Context, size)
}

func (b *Benchmark) submit() error {
	if b.Arch != arch.CDNA3 {
		return fmt.Errorf("%s requires gfx942; run with -arch cdna3 -gpu mi300x", kernelName)
	}
	if err := b.Validate(); err != nil {
		return err
	}
	code := insts.LoadKernelCodeObjectFromBytes(b.codeObject(), kernelName)
	if code == nil {
		return fmt.Errorf("failed to load %s kernel", kernelName)
	}
	b.rt.SelectGPU(b.Context, b.GPUs[0])
	b.Queue = b.rt.CreateCommandQueue(b.Context)
	input := b.initMemory()
	grid := [3]uint32{uint32(b.threads()), 1, 1}
	group := [3]uint16{uint16(b.groupSize()), 1, 1}
	if b.Sweep == "tile" {
		args := struct {
			Input, Output                     gpuruntime.Ptr
			RowStride, Reads, Pitch, LogWidth uint32
		}{input, b.GOut, uint32(b.RowStrideBytes), uint32(b.ReadsPerLane), uint32(b.tilePitch()), b.LogWidth()}
		b.rt.EnqueueLaunchKernel(b.Queue, code, grid, group, &args)
	} else if b.Sweep == "page" {
		args := pageKernelArgs{
			input, b.GOut, uint32(b.LaneStrideBytes), uint32(b.ReadsPerLane),
			uint32(b.pitch()), uint32(b.groupSize()),
		}
		b.rt.EnqueueLaunchKernel(b.Queue, code, grid, group, &args)
	} else if b.LoadMode == "buffer" {
		if uint64(input)>>48 != 0 {
			return fmt.Errorf("buffer base exceeds 48 bits")
		}
		layout := b.layout()
		args := bufferKernelArgs{
			layout.descriptor(input, b.CacheSwizzle), b.GOut, uint32(layout.indexStep), uint32(b.ReadsPerLane),
		}
		b.rt.EnqueueLaunchKernel(b.Queue, code, grid, group, &args)
	} else {
		args := kernelArgs{input, b.GOut, uint32(b.LaneStrideBytes), uint32(b.ReadsPerLane)}
		b.rt.EnqueueLaunchKernel(b.Queue, code, grid, group, &args)
	}
	return nil
}

func (b *Benchmark) initMemory() gpuruntime.Ptr {
	gIn := b.initInput()

	output := make([]uint32, b.threads())
	for i := range output {
		output[i] = ^uint32(0)
	}
	b.GOut = b.allocate(uint64(b.threads() * 4))
	b.Upload(b.rt, b.Queue, b.GOut, output)
	return gIn
}

type pageKernelArgs struct {
	Input, Output                   gpuruntime.Ptr
	Stride, Reads, Pitch, GroupSize uint32
}

func (b *Benchmark) pitch() int { return (63*b.LaneStrideBytes + loadBytes + 127) / 128 * 128 }

func (b *Benchmark) pageOffset(i int) int {
	return i/waveSize*b.pitch() + i%waveSize*b.LaneStrideBytes
}

func (b *Benchmark) tilePitch() int {
	if b.WaveLayout == "shared" {
		return 0
	}
	return (b.Span() + 127) / 128 * 128
}

func (b *Benchmark) initInput() gpuruntime.Ptr {
	if b.Sweep == "tile" {
		span := (b.NumWaves-1)*b.tilePitch() + b.Span()
		data := make([]uint32, span/4)
		for i := range data {
			data[i] = inputAt(i * 4)
		}
		base := b.allocate(uint64(span))
		b.Upload(b.rt, b.Queue, base, data)
		return base
	}
	if b.Sweep == "page" {
		// Every group reads the same aligned input, but each wave within it
		// has a distinct region. Initialize only the words touched by the kernel.
		const mask = (2 << 20) - 1
		span := b.pageOffset(b.groupSize()-1) + loadBytes
		base := (b.allocate(uint64(span+mask)) + mask) &^ gpuruntime.Ptr(mask)
		for i := range b.groupSize() {
			b.Upload(b.rt, b.Queue, base+gpuruntime.Ptr(b.pageOffset(i)), []uint32{uint32(i + 1)})
		}
		return base
	}
	stride := b.LaneStrideBytes
	layout := b.layout()
	span := layout.byteOffset(63) + loadBytes
	gIn := b.allocate(uint64(span))
	if span <= 63*maxStride+loadBytes {
		data := make([]uint32, span/4)
		for lane := range waveSize {
			data[layout.byteOffset(lane)/4] = inputAt(lane * stride)
		}
		b.Upload(b.rt, b.Queue, gIn, data)
	} else {
		for lane := range waveSize {
			b.Upload(b.rt, b.Queue, gIn+gpuruntime.Ptr(layout.byteOffset(lane)), []uint32{inputAt(lane * stride)})
		}
	}
	return gIn
}

func (b *Benchmark) verify() error {
	output := make([]uint32, b.threads())
	if err := benchmarks.Read(b.rt, b.Readback, output); err != nil {
		return err
	}
	loads := b.ReadsPerLane

	for i, got := range output {
		want := uint32(loads) * inputAt((i%waveSize)*b.LaneStrideBytes)
		if b.Sweep == "page" {
			want = uint32(loads) * uint32(i%b.groupSize()+1)
		}
		if b.Sweep == "tile" {
			want = uint32(loads) * inputAt(i/waveSize*b.tilePitch()+b.Offset(i%waveSize))
		}
		if got != want {
			return fmt.Errorf("thread %d: expected %d, got %d", i, want, got)
		}
	}
	log.Printf("Verified %d lane results against CPU", len(output))
	return nil
}

// Step launches the kernel, then reads back and verifies every lane.
func (b *Benchmark) Step() error {
	if err := b.Prepare(); err != nil {
		return err
	}
	if err := b.ReleaseUploads(b.rt); err != nil {
		return err
	}
	switch b.Phase {
	case 0:
		if err := b.submit(); err != nil {
			return err
		}
		b.Phase = 1
	case 1:
		if !b.Verification {
			b.Ended = true
			return nil
		}
		b.Readback = benchmarks.Download(b.rt, b.Queue, b.GOut, b.threads()*4)
		b.Phase = 2
	case 2:
		if err := b.verify(); err != nil {
			return err
		}
		b.Ended = true
	}
	return nil
}

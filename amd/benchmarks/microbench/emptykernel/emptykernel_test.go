package emptykernel

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestStreamSelection(t *testing.T) {
	for _, tt := range []struct {
		index          int
		mode, sequence string
		queue, next    rt.CommandQueue
	}{
		{0, "each", "", 1, 2},
		{2, "each", "", 2, 9},
		{4, "end", "ABA", 4, 9},
	} {
		s := sim.MakeBuilder().Build()
		storage := mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(8 * mem.GB).Build("GlobalStorage")
		spec := rt.DefaultRuntimeSpec()
		spec.Devices = []rt.DeviceProperties{{CUCount: 304, DRAMSize: 4 * mem.GB}}
		r := rt.NewRuntime(s, "Runtime", spec, vm.NewPageTable(spec.Log2PageSize), storage)
		b := NewBenchmark(r)
		b.SelectGPU([]int{1})
		b.Arch, b.StreamIndex, b.SyncMode = arch.CDNA3, tt.index, tt.mode
		b.LaunchCount, b.LaunchSequence = 3, tt.sequence
		for launch := 0; launch < 3; {
			if err := b.Step(); err != nil {
				t.Fatal(err)
			}
			if b.Queue != tt.queue || b.StreamIndex != tt.index {
				t.Fatalf("stream %d selected queue %d", tt.index, b.Queue)
			}
			if tt.index != 0 && b.kernels[0].SourceSHA256 != sha256.Sum256(cdna3SequenceHSACOBytes) {
				t.Fatal("fixed stream changed HIP image")
			}
			n := drain(t, b)
			if (tt.mode == "each" && n != 1) || (tt.mode == "end" && n != 3) {
				t.Fatal("incorrect phase boundary")
			}
			launch += n
			if launch == 1 {
				b = restored(t, b)
			}
		}
		if got := r.CreateCommandQueue(b.Context); got != tt.next {
			t.Fatalf("next queue %d, want %d", got, tt.next)
		}
	}
}

func drain(t *testing.T, b *Benchmark) int {
	t.Helper()
	count := 0
	for {
		cmd, ok := b.rt.TakeCommand(b.Queue)
		if !ok {
			return count
		}
		if !cmd.Internal {
			if cmd.Kind != rt.LaunchKernel {
				t.Fatal("expected only HIP launches")
			}
			count++
		}
		b.rt.CompleteCommand(b.Queue, cmd, 0)
	}
}

func restored(t *testing.T, b *Benchmark) *Benchmark {
	t.Helper()
	var data bytes.Buffer
	if err := b.SaveCheckpoint(&data); err != nil {
		t.Fatal(err)
	}
	b = NewBenchmark(b.rt)
	if err := b.LoadCheckpoint(&data); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInvalidStreams(t *testing.T) {
	for _, state := range []State{
		{Arch: arch.CDNA3, StreamIndex: -1},
		{Arch: arch.CDNA3, StreamIndex: 1},
		{Arch: arch.CDNA4, StreamIndex: 4},
		{Arch: arch.CDNA3, StreamIndex: 2, ReleaseFence: "none"},
		{Arch: arch.CDNA3, StreamIndex: 2, LaunchCount: 6},
	} {
		b := &Benchmark{State: &state}
		if err := b.validateLaunchSequence(); err == nil {
			t.Fatalf("accepted %+v", state)
		}
	}
}

func TestSingleLaunchImageAfterRestore(t *testing.T) {
	for _, tt := range []struct {
		name  string
		hip   bool
		image []byte
	}{
		{"HIP", true, cdna3SequenceHSACOBytes},
		{"legacy", false, cdna3HSACOBytes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := &Benchmark{State: &State{Arch: arch.CDNA3, HIPImage: tt.hip}}
			b.Checkpoint = benchmarks.NewCheckpoint(b.State, b.bind)
			b.loadProgram()
			want := sha256.Sum256(tt.image)
			if b.kernels[0].SourceSHA256 != want {
				t.Fatal("wrong single-launch source image")
			}
			var buf bytes.Buffer
			if err := b.SaveCheckpoint(&buf); err != nil {
				t.Fatal(err)
			}
			b.HIPImage = !tt.hip
			b.loadProgram()
			if b.kernels[0].SourceSHA256 == want {
				t.Fatal("expected distinct source images")
			}
			if err := b.LoadCheckpoint(&buf); err != nil {
				t.Fatal(err)
			}
			if b.HIPImage != tt.hip || b.kernels[0].SourceSHA256 != want {
				t.Fatal("source image changed after checkpoint")
			}
		})
	}
}

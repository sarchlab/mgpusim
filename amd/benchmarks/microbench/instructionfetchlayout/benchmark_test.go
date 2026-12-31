package instructionfetchlayout

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestLayouts(t *testing.T) {
	for _, shift := range []int{0, 64, 128, 256, 508, 512, 516, 768} {
		b := &Benchmark{State: &State{Parameters: Parameters{shift, 1, 4, 2}, Arch: arch.CDNA3, GPUs: []int{1}}}
		if err := b.bind(); err != nil {
			t.Fatal(err)
		}
		co := b.kernel
		if co.Symbol.Name != fmt.Sprintf("instruction_fetch_layout_%d", shift) ||
			co.KernargSegmentByteSize != 112 || co.KernargPreloadLength != 11 || co.KernargPreloadOffset != 0 {
			t.Fatalf("wrong descriptor at shift %d", shift)
		}
	}
	for _, p := range []Parameters{{4, 1, 4, 2}, {0, 2, 4, 2}, {0, 1, 8, 2}, {0, 16, 4, 1}} {
		if p.Validate() == nil {
			t.Fatalf("accepted invalid configuration %+v", p)
		}
	}
	b := &Benchmark{State: &State{Parameters: Parameters{0, 16, 4, 2}, Arch: arch.CDNA4, GPUs: []int{1}}}
	if b.bind() == nil {
		t.Fatal("accepted gfx950")
	}
}

func testBenchmark(t *testing.T) *Benchmark {
	t.Helper()
	s := sim.MakeBuilder().Build()
	storage := mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(8 * mem.GB).Build("GlobalStorage")
	spec := rt.DefaultRuntimeSpec()
	spec.Devices = []rt.DeviceProperties{{CUCount: 304, DRAMSize: 4 * mem.GB}}
	r := rt.NewRuntime(s, "Runtime", spec, vm.NewPageTable(spec.Log2PageSize), storage)
	b := NewBenchmark(r)
	b.SelectGPU([]int{1})
	b.SetVerification(true)
	b.ShiftBytes, b.Workgroups = 512, 16
	return b
}

// Drain Runtime commands one host step at a time, as the runner does.
func step(t *testing.T, b *Benchmark) {
	t.Helper()
	if err := b.Step(); err != nil {
		t.Fatal(err)
	}
	visible := 0
	for {
		cmd, ok := b.rt.TakeCommand(b.Queue)
		if !ok {
			break
		}
		if !cmd.Internal {
			visible++
			if cmd.Kind != rt.LaunchKernel || len(cmd.Packets) != 1 {
				t.Fatal("expected only the target launch")
			}
			pkt := cmd.Packets[0]
			if pkt.Packet.GridSizeX != 4096 || pkt.Packet.WorkgroupSizeX != 256 ||
				pkt.Preload.Dwords != 11 || binary.LittleEndian.Uint32(pkt.Preload.Data[4:]) != 0x20104001 {
				t.Fatal("incorrect geometry or GEMM preload")
			}
		}
		b.rt.CompleteCommand(b.Queue, cmd, 0)
	}
	if visible != 1 {
		t.Fatalf("got %d visible commands in the step", visible)
	}
}

func TestLaunchPairSurvivesCheckpoint(t *testing.T) {
	b := testBenchmark(t)
	step(t, b)
	var buf bytes.Buffer
	if err := b.SaveCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	restored := NewBenchmark(b.rt)
	if err := restored.LoadCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	if restored.Phase != 1 || restored.Queue != b.Queue || restored.kernel.Symbol.Name != b.kernel.Symbol.Name {
		t.Fatal("lost launch order, queue or symbol")
	}
	args := restored.args()
	if binary.Size(args) != 112 || args.Errors != b.Errors.Address+256 || b.Errors.ByteSize != 512 {
		t.Fatal("the second launch must use the next 64 flag words")
	}
	step(t, restored)
	if err := restored.Step(); err != nil || !restored.IsEnded() {
		t.Fatalf("failed to verify untouched flags: %v", err)
	}
}

func TestRejectErrorFromEitherLaunch(t *testing.T) {
	for _, index := range []int{0, 127} {
		b := testBenchmark(t)
		step(t, b)
		step(t, b)
		flags := make([]uint32, 128)
		if err := b.rt.ReadHost(b.Errors, flags); err != nil {
			t.Fatal(err)
		}
		flags[index] = 1
		if err := b.rt.WriteHost(b.Errors, flags); err != nil {
			t.Fatal(err)
		}
		if err := b.Step(); err == nil {
			t.Fatalf("accepted error at index %d", index)
		}
	}
}

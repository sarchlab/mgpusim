package dispatchvariants

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/vm"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	rt "github.com/sarchlab/mgpusim/v5/amd/runtime"
)

func TestDispatchABI(t *testing.T) {
	for _, test := range []struct {
		name    string
		size    int
		preload int
	}{
		{"bare", 0, 0}, {"unused_args", 20, 0}, {"same_end", 280, 0},
		{"cp_end", 280, 5}, {"one_read", 280, 0}, {"arg_only", 280, 0},
		{"stencil2d_kernel", 280, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := &Benchmark{State: &State{Variant: test.name, Gpus: []int{1}, Arch: arch.CDNA3,
				LaunchCount: 256, GridSide: 4, BlockSide: 16, Src: 0x1234, Dst: 0x5678}}
			if err := b.bind(); err != nil {
				t.Fatal(err)
			}
			k := b.kernel
			if k.Symbol.Name != test.name || int(k.KernargSegmentByteSize) != test.size ||
				k.KernargPreloadOffset != 0 || int(k.KernargPreloadLength) != test.preload {
				t.Fatal("unexpected code object descriptor")
			}
			args := b.args([3]uint32{64, 64, 1}, [3]uint16{16, 16, 1})
			if test.size == 0 {
				if args != nil {
					t.Fatal("bare must have no argument buffer")
				}
				return
			}
			raw := make([]byte, test.size)
			if n, err := binary.Encode(raw, binary.LittleEndian, args); err != nil || n != test.size {
				t.Fatalf("encoding produced %d bytes, %v", n, err)
			}
			le := binary.LittleEndian
			if le.Uint64(raw) != 0x1234 || le.Uint64(raw[8:]) != 0x5678 || le.Uint32(raw[16:]) != 64 {
				t.Fatal("incorrect explicit arguments")
			}
			if test.size == 280 && (le.Uint32(raw[24:]) != 4 || le.Uint32(raw[28:]) != 4 ||
				le.Uint32(raw[32:]) != 1 || le.Uint32(raw[36:]) != 0x00100010 ||
				le.Uint16(raw[40:]) != 1 || le.Uint16(raw[88:]) != 2) {
				t.Fatal("incorrect hidden arguments")
			}
		})
	}
}

func TestInvalidParameters(t *testing.T) {
	for _, change := range []func(*State){
		func(s *State) { s.Arch = arch.CDNA4 }, func(s *State) { s.Variant = "cp_check" },
		func(s *State) { s.LaunchCount = 2 }, func(s *State) { s.GridSide = 17 },
		func(s *State) { s.BlockSide = 33 }, func(s *State) { s.GridSide, s.BlockSide = 1, 2 },
	} {
		b := &Benchmark{State: &State{Variant: "bare", Gpus: []int{1}, Arch: arch.CDNA3,
			LaunchCount: 16, GridSide: 4, BlockSide: 16}}
		change(b.State)
		if err := b.bind(); err == nil {
			t.Fatalf("unexpectedly accepted %+v", b.State)
		}
	}
}

// Use the runtime queue without running a simulator. Complete one host phase
// at a time to inspect the commands on both sides of a checkpoint.
func step(t *testing.T, b *Benchmark) []rt.Command {
	t.Helper()
	if err := b.Step(); err != nil {
		t.Fatal(err)
	}
	var work []rt.Command
	for {
		cmd, ok := b.rt.TakeCommand(b.Queue)
		if !ok {
			return work
		}
		if !cmd.Internal {
			work = append(work, cmd)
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
	next := NewBenchmark(b.rt)
	if err := next.LoadCheckpoint(&data); err != nil {
		t.Fatal(err)
	}
	return next
}

func TestQueueAndCheckpoint(t *testing.T) {
	s := sim.MakeBuilder().Build()
	storage := mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(8 * mem.GB).Build("GlobalStorage")
	spec := rt.DefaultRuntimeSpec()
	spec.Devices = []rt.DeviceProperties{{CUCount: 304, DRAMSize: 4 * mem.GB}}
	r := rt.NewRuntime(s, "Runtime", spec, vm.NewPageTable(spec.Log2PageSize), storage)
	b := NewBenchmark(r)
	b.SelectGPU([]int{1})
	b.SetVerification(true)
	b.Variant, b.LaunchCount = "cp_end", 16
	uploads := step(t, b)
	src, dst := b.Src, b.Dst
	if len(uploads) != 2 || uploads[0].Dst != src || uploads[1].Dst != dst || src == dst {
		t.Fatalf("wrong uploads: %v", uploads)
	}
	for i := range b.LaunchCount {
		commands := step(t, b)
		if len(commands) != 1 || commands[0].Kind != rt.LaunchKernel {
			t.Fatalf("launch %d: expected exactly one kernel", i+1)
		}
		packet := commands[0].Packets[0]
		p := packet.Packet
		if p.GridSizeX != 64 || p.GridSizeY != 64 || p.WorkgroupSizeX != 16 || p.WorkgroupSizeY != 16 ||
			packet.Preload.Dwords != 5 || binary.LittleEndian.Uint64(packet.Preload.Data[:8]) != uint64(src) ||
			binary.LittleEndian.Uint64(packet.Preload.Data[8:16]) != uint64(dst) {
			t.Fatalf("launch %d: wrong packet or preload", i+1)
		}
		src, dst = dst, src
		if i == 0 {
			b = restored(t, b)
		}
		if b.Src != src || b.Dst != dst || b.Phase != i+2 {
			t.Fatalf("wrong continuation after launch %d", i+1)
		}
	}
	copies := step(t, b)
	if len(copies) != 2 || copies[0].Src != src || copies[1].Src != dst {
		t.Fatal("expected both readbacks in current pointer order")
	}
	x, y := inputs(64)
	for i, data := range [][]float32{x, y} {
		if err := r.WriteHost(b.Readbacks[i], data); err != nil {
			t.Fatal(err)
		}
	}
	readbacks := b.Readbacks
	b = restored(t, b)
	if b.Readbacks != readbacks || b.Phase != b.LaunchCount+2 || !b.Verification || b.IsEnded() {
		t.Fatal("lost readback state before verification")
	}
	if err := b.Step(); err != nil || !b.IsEnded() {
		t.Fatalf("verification did not finish: %v", err)
	}
}

func TestStencilBoundariesAndTolerance(t *testing.T) {
	x, y := inputs(3)
	stencil(x, y, 3)
	if y[0] != 0 || x[0] != 7.0/32 || y[4] != .5*x[4]+.1*(x[1]+x[7]+x[3]+x[5])+.025*(x[0]+x[2]+x[6]+x[8]) {
		t.Fatal("incorrect first stencil step")
	}
	got := append([]float32(nil), y...)
	got[4] += 1e-6
	if check(got, y, 3, true) != nil || check(got, y, 3, false) == nil {
		t.Fatal("only a written interior may use the stencil tolerance")
	}
	got[0] = math.Float32frombits(1 << 31)
	if check(got, y, 3, true) == nil {
		t.Fatal("accepted a boundary bit change")
	}
	got[0], got[4] = 0, float32(math.NaN())
	if check(got, y, 3, true) == nil {
		t.Fatal("accepted NaN")
	}
}

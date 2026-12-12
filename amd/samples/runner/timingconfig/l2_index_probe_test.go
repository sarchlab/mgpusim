package timingconfig

import (
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/l2indexprobe"
	"github.com/sarchlab/mgpusim/v5/amd/runtime"
)

// A ring can verify even if a change to allocation order has broken its
// physical index pattern. Inspect the actual upload before simulation starts.
func TestMI300XL2IndexProbePlacement(t *testing.T) {
	probe := l2indexprobe.Parameters{Pattern: "xor", Layout: "tile_shifted", BaseCount: 24, Slot: -1}
	checkPlacement(t, probe, 8<<20, 8<<20)
	var va uint64
	for _, slot := range []int{0, 8, 31} {
		window := l2indexprobe.Parameters{
			Pattern: "xor", Layout: "tile_shifted", BaseCount: 128, Placement: "fast", Slot: slot,
		}
		start := checkPlacement(t, window, 64<<20, 2<<20)
		if va != 0 && start != va {
			t.Fatalf("slot %d changed target VA from %#x to %#x", slot, va, start)
		}
		va = start
	}
}

func checkPlacement(t *testing.T, params l2indexprobe.Parameters, size, chunk int) uint64 {
	t.Helper()
	p := buildMigrationPlatform(t, "mi300x", func(b Builder) Builder {
		return b.WithNumGPUs(1)
	})
	rt := p.driver.Resources.Runtime
	b := l2indexprobe.NewBenchmark(rt)
	b.Arch = arch.CDNA3
	b.SelectGPU([]int{1})
	b.Parameters = params
	if err := b.Step(); err != nil {
		t.Fatal(err)
	}

	var start uint64
	copied := 0
	for cmd, ok := rt.TakeCommand(b.Queue); ok; cmd, ok = rt.TakeCommand(b.Queue) {
		if cmd.Kind == runtime.CopyH2D && !cmd.Internal && cmd.ByteSize == chunk {
			if copied == 0 {
				start = uint64(cmd.Dst)
			}
			if uint64(cmd.Dst) != start+uint64(copied) {
				t.Fatalf("upload gap at %d", copied)
			}
			copied += chunk
		}
	}
	if start == 0 || start%uint64(size) != 0 || copied != size {
		t.Fatalf("missing or unaligned upload, VA %#x, copied %d", start, copied)
	}
	pid := rt.QueuePID(b.Queue)
	var first uint64
	for off := uint64(0); off < uint64(size); {
		page, ok := p.driver.Resources.PageTable.Find(pid, start+off)
		if !ok || page.VAddr != start+off || page.PageSize == 0 || rt.DeviceIDByPAddr(page.PAddr) != 1 {
			t.Fatalf("expected GPU page at VA %#x, got %+v", start+off, page)
		}
		if off == 0 {
			first = page.PAddr
			base, reserved := rt.PageTablePool(1)
			aligned := (base + reserved + uint64(size) - 1) &^ (uint64(size) - 1)
			want := aligned + uint64(max(params.Slot, 0)*chunk)
			if first != want {
				t.Fatalf("payload PA %#x, want %#x for %+v", first, want, params)
			}
		}
		if page.PAddr != first+off {
			t.Fatalf("VA %#x maps to PA %#x, want contiguous PA %#x", start+off, page.PAddr, first+off)
		}
		off += page.PageSize
	}
	return start
}

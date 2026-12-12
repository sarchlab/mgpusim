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
	const size = 8 << 20
	p := buildMigrationPlatform(t, "mi300x", func(b Builder) Builder {
		return b.WithNumGPUs(1)
	})
	rt := p.driver.Resources.Runtime
	b := l2indexprobe.NewBenchmark(rt)
	b.Arch = arch.CDNA3
	b.SelectGPU([]int{1})
	b.Parameters = l2indexprobe.Parameters{Pattern: "xor", Layout: "tile_shifted", BaseCount: 24}
	if err := b.Step(); err != nil {
		t.Fatal(err)
	}

	var start uint64
	for cmd, ok := rt.TakeCommand(b.Queue); ok; cmd, ok = rt.TakeCommand(b.Queue) {
		if cmd.Kind == runtime.CopyH2D && !cmd.Internal && cmd.ByteSize == size {
			start = uint64(cmd.Dst)
			break
		}
	}
	if start == 0 || start%size != 0 {
		t.Fatalf("missing or unaligned 8 MiB upload, VA %#x", start)
	}
	pid := rt.QueuePID(b.Queue)
	var first uint64
	for off := uint64(0); off < size; {
		page, ok := p.driver.Resources.PageTable.Find(pid, start+off)
		if !ok || page.VAddr != start+off || page.PageSize == 0 || rt.DeviceIDByPAddr(page.PAddr) != 1 {
			t.Fatalf("expected GPU page at VA %#x, got %+v", start+off, page)
		}
		if off == 0 {
			first = page.PAddr
			if first%size != 0 {
				t.Fatalf("payload PA %#x is not 8 MiB aligned", first)
			}
		}
		if page.PAddr != first+off {
			t.Fatalf("VA %#x maps to PA %#x, want contiguous PA %#x", start+off, page.PAddr, first+off)
		}
		off += page.PageSize
	}
}

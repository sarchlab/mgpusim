package timingconfig

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	simulation "github.com/sarchlab/akita/v5/sim"
	directconnection "github.com/sarchlab/akita/v5/sim/messaging/direct"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi300x"
	"github.com/sarchlab/mgpusim/v5/amd/sampling"
)

// The platform tells the runtime the largest cache line of its GPUs, through
// the handle of each built GPU, so that no two allocations share a line: 64
// bytes on R9 Nano, where every cache has that line, and 128 bytes on MI300X,
// whose vector L1 and L2 lines are twice its instruction and MALL lines.
func TestRuntimeLearnsTheCacheLineOfTheGPUs(t *testing.T) {
	for _, tc := range []struct {
		gpuType string
		want    uint64
	}{{"r9nano", 64}, {"mi300x", 128}} {
		t.Run(tc.gpuType, func(t *testing.T) {
			s := simulation.MakeBuilder().Build()
			t.Cleanup(func() {
				if err := s.Terminate(); err != nil {
					t.Error(err)
				}
			})

			rt := MakeBuilder().WithSimulation(s).WithNumGPUs(2).WithGPUType(tc.gpuType).Build()
			if got := rt.CacheLineBytes(); got != tc.want {
				t.Fatalf("the runtime was told %d-byte cache lines, want %d", got, tc.want)
			}
		})
	}
}

// A GPU built with other lines reports them on its handle: an MI300X with
// 512-byte lines, and memory banks interleaved at that size to hold them,
// which a platform of such GPUs passes on to its runtime.
func TestABuiltGPUReportsItsCacheLine(t *testing.T) {
	s := simulation.MakeBuilder().Build()
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})

	b := MakeBuilder().WithSimulation(s).WithNumGPUs(1).WithGPUType("mi300x")
	b.adjustConfigForGPUType()
	b.globalStorage = mem.MakeStorageBuilder().WithSimulation(s).WithCapacity(2 * deviceBytes).Build("Storage")
	b.sampler = sampling.NewSimulationEngine(s, 1, 0, false)
	b.createRDMAAddressMapper()

	builder := b.createGPUBuilder(nil, 1).(mi300x.Builder).WithLog2CacheLineSize(9).WithLog2MemoryBankInterleavingSize(9)
	conn := directconnection.NewConnection("External", s, timing.GHz)
	gpu := b.createGPU(1, builder, directTestNetwork{conn: conn})

	if gpu.CacheLineBytes != 512 {
		t.Fatalf("the GPU reports %d-byte cache lines, want the 512 it was built with", gpu.CacheLineBytes)
	}
}

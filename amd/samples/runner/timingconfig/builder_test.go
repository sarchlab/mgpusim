package timingconfig

import (
	"fmt"
	"testing"

	"github.com/sarchlab/akita/v5/mem/datamover"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/waferscale"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
	"github.com/sarchlab/mgpusim/v5/amd/timing/rdma"
)

// buildPlatform assembles a platform of the given GPU type and count. The
// assembly exercises the port naming, the port assignment, and the mapper
// snapshotting of all the components, all of which panic on error.
func buildPlatform(t *testing.T, gpuType string, numGPUs int) {
	t.Helper()

	s := simulation.MakeBuilder().
		WithOutputPath(t.TempDir() + "/sim.sqlite3").
		Build()
	defer s.Terminate()

	gpuDriver := MakeBuilder().
		WithSimulation(s).
		WithNumGPUs(numGPUs).
		WithGPUType(gpuType).
		Build()

	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}

	if gpuDriver == nil {
		t.Fatal("driver must not be nil")
	}

	if gpuDriver.GetNumGPUs() != numGPUs {
		t.Fatalf("expected %d GPUs, got %d", numGPUs, gpuDriver.GetNumGPUs())
	}

	found := make(map[string]bool)
	for _, c := range s.Components() {
		found[c.Name()] = true
		if unit, ok := c.(*cu.Comp); ok && gpuType == "mi300x" && unit.Spec.Freq != 1680*timing.MHz {
			t.Fatalf("%s clock is %v; expected the 1680 MHz MI300X preset", unit.Name(), unit.Spec.Freq)
		}
		if unit, ok := c.(*cu.Comp); ok {
			checkIssueTiming(t, unit, gpuType == "mi300x")
		}
		checkRouting(t, s, c, numGPUs)
	}
	if !found["Driver"] {
		t.Fatal("driver must be registered with the simulation")
	}

	cpName := "GPU[1].CommandProcessor"
	if !found[cpName] {
		t.Fatalf("component %s must be registered", cpName)
	}
}

func TestBuildR9NanoPlatform(t *testing.T) {
	buildPlatform(t, "r9nano", 1)
}

func TestBuildR9NanoMultiGPUPlatform(t *testing.T) {
	buildPlatform(t, "r9nano", 2)
}

func TestBuildMI300XPlatform(t *testing.T) {
	buildPlatform(t, "mi300x", 1)
}

func TestBuildMI300XMultiGPUPlatform(t *testing.T) { buildPlatform(t, "mi300x", 2) }

// TestBuildWaferScalePlatform builds the 5x5 baseline wafer. The other
// wafer-scale tests are in the waferscale package.
func TestBuildWaferScalePlatform(t *testing.T) {
	buildPlatform(t, "waferscale", waferscale.DefaultMesh.NumTiles())
}

func checkRouting(t *testing.T, s *simulation.Simulation, c any, numGPUs int) {
	t.Helper()
	switch c := c.(type) {
	case *rdma.Comp:
		mapper := c.Spec.RemoteRDMAAddressTable
		if len(mapper.Destinations) != numGPUs+1 || mapper.Find(0) != cpuMemoryTop {
			t.Fatal("missing CPU/GPU routing slots")
		}
		for i := 1; i <= numGPUs; i++ {
			name := fmt.Sprintf("GPU[%d].RDMA", i)
			var destination messaging.RemotePort
			for _, peer := range s.Components() {
				if r, ok := peer.(*rdma.Comp); ok && r.Name() == name {
					destination = r.Ports.RDMADataOutside.AsRemote()
				}
			}
			if destination == "" || mapper.Find(uint64(i)*mapper.InterleavingSize) != destination {
				t.Fatalf("%s routes GPU %d incorrectly", c.Name(), i)
			}
		}
		if c.Spec.LocalModules.Fallback != c.Ports.RDMARequestInside.AsRemote() {
			t.Fatal("wrong local fallback")
		}
	case *datamover.Comp:
		for _, dst := range c.Spec.Inside.Destinations {
			if dst == "" {
				t.Fatal("empty DMA destination")
			}
		}
		if len(c.Spec.Inside.Destinations) == 0 {
			t.Fatal("missing DMA routes")
		}
	}
}

// issueTiming is the part of a compute unit's Spec that sets when
// instructions issue.
type issueTiming struct {
	rotation, valuOverlap, uniformVALU bool
	sccToBranch, indirectJump          int
	instBlock, instBuf, blockCycles    int
	prefetchLines                      int
}

// checkIssueTiming verifies that only the MI300X preset uses the measured
// issue cadence: one SIMD served per cycle, overlapped VALU issue, f64 at the
// same cost, an 8-cycle wait from a scalar ALU instruction to a branch on
// SCC, one issue turn before the target of an indirect jump is requested, and
// two 32-byte instruction blocks per wavefront. Its instruction cache reads
// ahead, so its compute units do not.
func checkIssueTiming(t *testing.T, unit *cu.Comp, measured bool) {
	t.Helper()

	spec := unit.Spec
	got := issueTiming{
		rotation:      spec.IssueRotation,
		valuOverlap:   spec.VALUIssueOverlap,
		uniformVALU:   spec.UniformVALUCycles,
		sccToBranch:   spec.SCCToBranchCycles,
		indirectJump:  spec.IndirectJumpFetchCycles,
		instBlock:     spec.InstBlockByteSize,
		blockCycles:   spec.InstBlockFetchCycles,
		prefetchLines: spec.InstPrefetchLines,
	}
	if spec.InstBlockByteSize > 0 {
		got.instBuf = spec.InstBufByteSize
	}

	want := issueTiming{}
	if measured {
		want = issueTiming{rotation: true, valuOverlap: true, uniformVALU: true, sccToBranch: 8,
			indirectJump: 4, instBlock: 32, instBuf: 64, blockCycles: 16, prefetchLines: 0}
	}

	if got != want {
		t.Fatalf("%s issue timing is %+v; expected %+v", unit.Name(), got, want)
	}
}

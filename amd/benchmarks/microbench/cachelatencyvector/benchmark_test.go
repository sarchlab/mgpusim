package cachelatencyvector

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/internal/pointerchase"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem"
)

func TestChaseLengths(t *testing.T) {
	for _, tt := range []struct {
		name                  string
		nodes, laps, override int
		primer, timed         uint32
	}{
		{"default", 32768, 4, 0, 32768, 131073},
		{"floor whole lap", 64, 1, 0, 64, 131073},
		{"floor partial lap", 63, 1, 0, 63, 131072},
		{"ceiling whole lap", 8000000, 4, 0, 4194304, 16000001},
		{"ceiling partial lap", 8000001, 4, 0, 4194304, 16000000},
		{"explicit whole lap", 64, 4, 64, 64, 64},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := DefaultParameters()
			p.MeasureLaps, p.NumAccesses = tt.laps, tt.override
			if a, b := p.lengths(tt.nodes); a != tt.primer || b != tt.timed {
				t.Fatalf("got primer %d and chase %d, want %d and %d", a, b, tt.primer, tt.timed)
			}
		})
	}
}

func TestRestoreSubmittedVectorChase(t *testing.T) {
	s := sim.MakeBuilder().Build()
	rt := emusystem.MakeBuilder().WithSimulation(s).WithNumGPUs(1).WithArchitecture(arch.CDNA3).Build()
	b := NewBenchmark(rt)
	b.Arch, b.ArrayBytes, b.NumAccesses, b.ActiveLanes = arch.CDNA3, 4096, 37, 64
	b.SelectGPU([]int{1})
	b.SetVerification(true)
	r := runner.New(s, rt)
	r.AddBenchmark(b)
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	if _, err := r.Step(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "before-primer")
	if err := r.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	if b.Phase != 1 || b.IsEnded() {
		t.Fatal("checkpoint did not restore queued dispatches")
	}
	if err := r.Run(); err != nil {
		t.Fatal(err)
	}
	if b.Expected != [2]uint32{3456, 1472} || !b.IsEnded() {
		t.Fatalf("terminal offsets %v, ended %v", b.Expected, b.IsEnded())
	}
}

func TestOverwriteChainMatchesHIP(t *testing.T) {
	const count = (80 << 20) / 128
	order := pointerchase.ShuffledOrdinals(count, 42)
	packed := make([]byte, count*4)
	for i, node := range order {
		binary.LittleEndian.PutUint32(packed[int(node)*4:], order[(i+1)%count]*128)
	}
	// GNU libstdc++ std::shuffle(mt19937(42)), as used by the measured HIP executable.
	const want = "3dd388e4ab9749502f2ddcce03e0a07e22eaf5a97cf26b7d5d64b14b52969cf8"
	if got := fmt.Sprintf("%x", sha256.Sum256(packed)); got != want {
		t.Fatalf("successor table SHA-256 = %s", got)
	}
}

func TestOverwriteProbesFollowPreparedRing(t *testing.T) {
	for _, target := range []string{"same", "other"} {
		t.Run(target, func(t *testing.T) {
			s := sim.MakeBuilder().Build()
			rt := emusystem.MakeBuilder().WithSimulation(s).WithNumGPUs(1).WithArchitecture(arch.CDNA3).Build()
			b := NewBenchmark(rt)
			b.Arch, b.ArrayBytes, b.CachelineBytes, b.NumAccesses = arch.CDNA3, 32768, 128, 31
			b.InitialState, b.CopyTarget = "gpu_written", target
			b.SelectGPU([]int{1})
			b.SetVerification(true)
			r := runner.New(s, rt)
			r.AddBenchmark(b)
			if err := s.Initialize(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Terminate(); err != nil {
					t.Error(err)
				}
			})
			if err := r.Run(); err != nil {
				t.Fatal(err)
			}
			if b.Expected != [2]uint32{9216, 9216} {
				t.Fatal(b.Expected)
			}
		})
	}
}

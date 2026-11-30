package cachelatencyvector

import (
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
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

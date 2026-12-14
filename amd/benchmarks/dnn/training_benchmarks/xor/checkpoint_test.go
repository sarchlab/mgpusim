package xor

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"testing"

	simulation "github.com/sarchlab/akita/v5/sim"
	gpuruntime "github.com/sarchlab/mgpusim/v5/amd/runtime"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem"
)

func trainingSystem(t *testing.T) (*simulation.Simulation, *runner.Runner, *Benchmark, *gpuruntime.Runtime) {
	t.Helper()
	s := simulation.MakeBuilder().WithTaskTracking().Build()
	rt := emusystem.MakeBuilder().WithSimulation(s).Build()
	r := runner.New(s, rt)
	b := NewBenchmark(rt)
	b.Epoch = 3
	b.EnableTesting = true
	b.SelectGPU([]int{1})
	b.SetVerification(true)
	r.AddBenchmark(b)
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Terminate(); err != nil {
			t.Error(err)
		}
	})
	return s, r, b, rt
}

// allocated reports whether the runtime still records an allocation at an
// address. The page of a small allocation stays mapped while other
// allocations share it, so the record, not the mapping, tells.
func allocated(t *testing.T, rt *gpuruntime.Runtime, p gpuruntime.Ptr) bool {
	t.Helper()
	var buf bytes.Buffer
	if err := rt.SaveCheckpoint(&buf); err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Envelope struct {
			State struct {
				Contexts []struct {
					Buffers []struct {
						Address gpuruntime.Ptr `json:"Address"`
					} `json:"Buffers"`
				} `json:"Contexts"`
			} `json:"State"`
		} `json:"state"`
	}
	if err := json.Unmarshal(buf.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	for _, c := range saved.Envelope.State.Contexts {
		for _, b := range c.Buffers {
			if b.Address == p {
				return true
			}
		}
	}
	return false
}
func finishTraining(t *testing.T, s *simulation.Simulation, r *runner.Runner, b *Benchmark, path string) {
	t.Helper()
	if err := r.Run(); err != nil {
		t.Fatal(err)
	}
	state := b.trainer.State
	if !b.Ended || len(state.LastLoss) != 1 || math.IsNaN(state.LastLoss[0]) || state.LastLoss[0] <= 0 {
		t.Fatalf("invalid final training state: %+v", state.LastLoss)
	}
	for _, network := range state.Networks {
		if len(network.Operator.PendingFrees) != 0 {
			t.Fatal("deferred frees left at completion")
		}
	}
	if err := r.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(struct {
		Loss     []float64 `json:"loss"`
		Accuracy []float64 `json:"accuracy"`
		Time     int64     `json:"time"`
	}{state.LastLoss, state.LastAccuracy, int64(s.Engine().CurrentTime())})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".json", data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf(
		"three verified XOR training epochs and inference finished: loss %v, accuracy %v, time %d ps",
		state.LastLoss,
		state.LastAccuracy,
		s.Engine().CurrentTime(),
	)
}

//nolint:gocognit,funlen // Keep the fresh-process recovery scenario and assertions together.
func TestTrainingFreshProcessDeferredFree(t *testing.T) {
	if path := os.Getenv("MGPUSIM_XOR_RESTORE"); path != "" {
		s, r, b, _ := trainingSystem(t)
		if err := s.LoadCheckpoint(path); err != nil {
			t.Fatal(err)
		}
		finishTraining(t, s, r, b, path+".restored")
		return
	}
	path := filepath.Join(t.TempDir(), "pending-free.tar.gz")
	if !t.Run("uninterrupted", func(t *testing.T) {
		s, r, b, rt := trainingSystem(t)
		var pending []gpuruntime.Ptr
		for i := 0; i < 15; i++ {
			if _, err := r.Step(); err != nil {
				t.Fatal(err)
			}
			state := b.trainer.State
			if state.Phase == "forward" && len(state.Networks[0].Operator.PendingFrees) > 0 {
				pending = append(pending, state.Networks[0].Operator.PendingFrees...)
				break
			}
		}
		if len(pending) == 0 {
			t.Fatal("never reached a forward batch with pending frees")
		}
		for _, p := range pending {
			if !allocated(t, rt, p) {
				t.Fatalf("allocation %x released before its batch completed", p)
			}
		}
		if err := r.SaveCheckpoint(path); err != nil {
			t.Fatal(err)
		}
		// Drain the batch and complete the operator's step by hand, before
		// the next forward pass allocates: a released address can be handed
		// out again at once, so it is checked while nothing else can hold it.
		if err := s.Run(); err != nil {
			t.Fatal(err)
		}
		if err := b.trainer.TensorOperators[0].CompleteStep(); err != nil {
			t.Fatal(err)
		}
		for _, p := range pending {
			if allocated(t, rt, p) {
				t.Fatalf("allocation %x was not released after its batch completed", p)
			}
		}
		if _, err := r.Step(); err != nil {
			t.Fatal(err)
		}
		finishTraining(t, s, r, b, path+".uninterrupted")
	}) {
		return
	}
	debug.FreeOSMemory()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTrainingFreshProcessDeferredFree$", "-test.v")
	cmd.Env = append(os.Environ(), "MGPUSIM_XOR_RESTORE="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restored training: %v\n%s", err, output)
	} else {
		t.Logf("%s", output)
	}
	for _, suffix := range []string{"", ".json"} {
		want, err := os.ReadFile(path + ".uninterrupted" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path + ".restored" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(want, got) {
			t.Fatalf("fresh-process training changed final state %s", suffix)
		}
	}
}

func TestRepeatedSameProcessLoadRebindsCanonicalState(t *testing.T) {
	s, r, b, _ := trainingSystem(t)
	for i := 0; i < 5; i++ {
		if _, err := r.Step(); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "resume.tar.gz")
	if err := r.SaveCheckpoint(path); err != nil {
		t.Fatal(err)
	}
	address := b.State
	finishTraining(t, s, r, b, path+".first")
	want, err := os.ReadFile(path + ".first")
	if err != nil {
		t.Fatal(err)
	}
	for replay := 0; replay < 2; replay++ {
		if err := s.LoadCheckpoint(path); err != nil {
			t.Fatal(err)
		}
		if b.State != address || b.Checkpoint.State != address || b.trainer.State != &b.Trainer {
			t.Fatal("state/binding address diverged")
		}
		finishTraining(t, s, r, b, path+".replay")
		got, err := os.ReadFile(path + ".replay")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(want, got) {
			t.Fatal("same-process restore changed final simulator/trainer archive")
		}
	}
}

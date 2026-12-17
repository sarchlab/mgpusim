package runner_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sarchlab/mgpusim/v5/nvidia/platform"
	"github.com/sarchlab/mgpusim/v5/nvidia/runner"
)

// Two launches of the same kernel: the file lists both in order, each
// launch's cycles exclude the launch overhead, the warm second launch is not
// slower, and the last one ends when the simulation does.
func TestKernelTimesListsEveryLaunch(t *testing.T) {
	dir := t.TempDir()
	src, err := os.ReadFile("../trace/testdata/vectoradd/kernel-1.traceg")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kernel-1.traceg", "kernel-2.traceg"} {
		if err := os.WriteFile(filepath.Join(dir, name), src, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	list := "MemcpyHtoD,0x00007fb0fc400000,200000\nMemcpyHtoD,0x00007fb0fc430e00,200000\n" +
		"kernel-1.traceg\nkernel-2.traceg\n"
	if err := os.WriteFile(filepath.Join(dir, "kernelslist.g"), []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "times.json")
	device := platform.H100()
	result, err := runner.Run(runner.Options{TraceDir: dir, Device: device, KernelTimesFile: out})
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var times []runner.KernelTime
	if err := json.Unmarshal(data, &times); err != nil {
		t.Fatal(err)
	}

	if len(times) != 2 {
		t.Fatalf("want 2 launches, got %d: %s", len(times), data)
	}
	for i, kt := range times {
		if kt.Index != i || kt.Name != "_Z9vectorAddPKfS0_Pfi" {
			t.Errorf("launch %d: unexpected index/name %+v", i, kt)
		}
		if kt.Cycles == 0 || kt.Cycles != kt.EndCycle-kt.StartCycle {
			t.Errorf("launch %d: bad cycles %+v", i, kt)
		}
	}
	if times[0].StartCycle < device.LaunchOverheadLatency {
		t.Errorf("first launch starts before the launch overhead: %+v", times[0])
	}
	if times[1].StartCycle < times[0].EndCycle {
		t.Errorf("second launch overlaps the first: %+v", times)
	}
	// The second launch finds the inputs in L1/L2, so it must not be slower.
	if times[1].Cycles > times[0].Cycles {
		t.Errorf("the warm second launch is slower than the cold first: %+v", times)
	}
	if times[1].EndCycle != result.Cycles() {
		t.Errorf("last launch ends at %d, simulation at %d", times[1].EndCycle, result.Cycles())
	}
}

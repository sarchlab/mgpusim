package runner_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sarchlab/mgpusim/v5/nvidia/benchmark"
	"github.com/sarchlab/mgpusim/v5/nvidia/platform"
	"github.com/sarchlab/mgpusim/v5/nvidia/runner"
)

func TestOpcodeMixCountsEveryInstruction(t *testing.T) {
	dir := "../trace/testdata/vectoradd"
	path := filepath.Join(t.TempDir(), "mix.json")

	result, err := runner.Run(runner.Options{TraceDir: dir, Device: platform.H100(), OpcodeMixFile: path})
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var mix runner.OpcodeMix
	if err := json.Unmarshal(data, &mix); err != nil {
		t.Fatal(err)
	}

	var sum uint64
	for i, op := range mix.Opcodes {
		sum += op.Count
		if i > 0 && op.Count > mix.Opcodes[i-1].Count {
			t.Errorf("opcodes not sorted by count at %d", i)
		}
		if op.Match != "exact" && op.Match != "family" && op.Match != "similar" && op.Match != "default" {
			t.Errorf("%s: unexpected match %q", op.Opcode, op.Match)
		}
	}

	if sum != mix.Total || mix.Total == 0 {
		t.Fatalf("sum of counts %d, total %d", sum, mix.Total)
	}

	if mix.Total != result.NumInsts {
		t.Errorf("opcode mix total %d, simulated instructions %d", mix.Total, result.NumInsts)
	}

	if again := runner.CountOpcodes(benchmark.Load(dir)); again.Total != mix.Total {
		t.Errorf("CountOpcodes total %d, file total %d", again.Total, mix.Total)
	}
}

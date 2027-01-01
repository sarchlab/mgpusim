package mi300x_test

import (
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi300x"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/mi355x"
)

func TestIndependentPresets(t *testing.T) {
	a, b := mi300x.MakeBuilder(), mi355x.MakeBuilder()
	beforeA, beforeB := a.Device(), b.Device()
	if beforeA.InstructionTranslationProbe || beforeB.InstructionTranslationProbe {
		t.Fatal("CDNA presets must leave the instruction translation probe disabled")
	}
	if beforeA.Log2PageSize != 21 || beforeB.Log2PageSize != 21 {
		t.Fatal("expected 2 MiB system pages")
	}
	custom := a.WithLog2PageSize(12).WithFreq(timing.GHz).WithDramSize(2 * mem.GB).Device()
	if custom.Log2PageSize != 12 || custom.Freq != timing.GHz || custom.DRAMSize != 2*mem.GB {
		t.Fatalf("overrides not applied: %+v", custom)
	}
	if a.Device() != beforeA || b.Device() != beforeB ||
		mi300x.MakeBuilder().Device() != beforeA || mi355x.MakeBuilder().Device() != beforeB {
		t.Fatal("customizing a builder modified another device or preset")
	}
}

func TestLegacyMI355XConstructor(t *testing.T) {
	var legacy mi300x.Builder = mi300x.MakeMI355XBuilder()
	if legacy.Device() != mi355x.MakeBuilder().Device() || mi300x.MI355XShaderArrays != mi355x.NumShaderArray {
		t.Fatal("legacy and current MI355X presets differ")
	}
}

func TestShaderEnginePreset(t *testing.T) {
	if mi300x.MakeBuilder().Device().CUsPerSE != [4]int{9, 10, 9, 10} ||
		mi355x.MakeBuilder().Device().CUsPerSE != [4]int{} {
		t.Fatal("expected measured shader engine rotation only on MI300X")
	}
}

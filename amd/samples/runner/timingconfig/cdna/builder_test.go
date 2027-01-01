package cdna

import (
	"slices"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/timingconfig/shaderarray"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
)

func TestCDNARealtimeWait(t *testing.T) {
	for _, isa := range []arch.Type{arch.CDNA3, arch.CDNA4} {
		if got := MakeBuilder(Device{ISA: isa}).issueTiming.RealtimeWaitCycles; got != 40 {
			t.Fatalf("%s clock to issue after LGKM drain = %d, want 40", isa, got)
		}
	}
}

func TestCDNAReciprocalIssue(t *testing.T) {
	for _, isa := range []arch.Type{arch.CDNA3, arch.CDNA4} {
		if got := MakeBuilder(Device{ISA: isa}).issueTiming.ReciprocalIssueCycles; got != 16 {
			t.Fatalf("%s reciprocal to VALU distance = %d, want 16", isa, got)
		}
	}
}

func TestScalarToVMemDistanceOnlyOnMI300X(t *testing.T) {
	mi300x := MakeBuilder(Device{ISA: arch.CDNA3})
	mi355x := MakeBuilder(Device{ISA: arch.CDNA4})
	if got := mi300x.issueTiming.ScalarToVMemCycles; got != 8 {
		t.Fatalf("MI300X scalar to VMEM distance = %d, want 8", got)
	}
	if got := mi355x.issueTiming.ScalarToVMemCycles; got != 0 {
		t.Fatalf("MI355X scalar to VMEM distance = %d, want 0", got)
	}
}

func TestIndependentScalarSectorsOnlyOnMI300X(t *testing.T) {
	mi300x := MakeBuilder(Device{ISA: arch.CDNA3})
	mi355x := MakeBuilder(Device{ISA: arch.CDNA4})
	if !mi300x.atomicWaveSpec().IndependentScalarSectors || mi355x.atomicWaveSpec().IndependentScalarSectors {
		t.Fatal("unexpected scalar refresh policy")
	}
}

// Both devices use this cache geometry for the address mapping tests.
func testBuilder() Builder {
	return MakeBuilder(Device{ISA: arch.CDNA3, L2CacheSize: 4 * mem.MB})
}

func TestShaderEngineTopology(t *testing.T) {
	engines := [4]int{9, 10, 9, 10}
	b := MakeBuilder(Device{ISA: arch.CDNA3, NumShaderArray: 20 * NumXCD, NumCUPerShaderArray: 2,
		CUsPerSE: engines})
	for _, tc := range []struct {
		name   string
		device Device
		widths []int
		layout []int
	}{
		{"se pairs", b.Device(), []int{2, 2, 2, 2, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 2, 2, 2, 2, 2}, engines[:]},
		{"uniform pairs", b.WithNumShaderArray(19 * NumXCD).Device(), slices.Repeat([]int{2}, 19), engines[:]},
		{"small", b.WithNumShaderArray(NumXCD).Device(), []int{2}, nil},
		{"private", b.WithNumShaderArray(38 * NumXCD).WithNumCUPerShaderArray(1).Device(), slices.Repeat([]int{1}, 38), nil},
		{"wide", b.WithNumCUPerShaderArray(4).Device(), slices.Repeat([]int{4}, 20), nil},
		{"no SE data", Device{NumShaderArray: 20 * NumXCD, NumCUPerShaderArray: 2}, slices.Repeat([]int{2}, 20), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			widths := tc.device.shaderArrayWidths()
			if !slices.Equal(widths, tc.widths) {
				t.Fatalf("CUs per array %v, want %v", widths, tc.widths)
			}
			var active int
			for _, n := range widths {
				active += n
			}
			if got := tc.device.shaderEngineSizes(active); !slices.Equal(got, tc.layout) {
				t.Fatalf("CUs per SE %v, want %v", got, tc.layout)
			}
		})
	}
}

func TestInstructionTranslationProbeReachesCU(t *testing.T) {
	for _, isa := range []arch.Type{arch.CDNA3, arch.CDNA4} {
		for _, enabled := range []bool{false, true} {
			s := sim.MakeBuilder().Build()
			t.Cleanup(func() { _ = s.Terminate() })
			b := MakeBuilder(Device{ISA: isa, Log2PageSize: 21, InstructionTranslationProbe: enabled})
			mapper := &mem.AddressMapper{Destinations: []messaging.RemotePort{"L2.Top"}}
			sa := shaderarray.MakeBuilder().WithSimulation(s).WithNumCUs(1).
				WithLog2PageSize(b.Device().Log2PageSize).WithL1AddressMapper(mapper).WithL1TLBAddressMapper(mapper)
			got := b.withInstructionFetch(sa).Build("SA").CUs[0].Spec.InstructionTranslation
			var want cu.InstructionTranslationSpec
			if enabled {
				want = cu.InstructionTranslationSpec{
					PageBits: 21, RegionCycles: 100, WindowCycles: 635, OnlyPartialWindows: true,
				}
			}
			if got != want {
				t.Fatalf("%s probe enabled=%t: got %+v, want %+v", isa, enabled, got, want)
			}
		}
	}
}

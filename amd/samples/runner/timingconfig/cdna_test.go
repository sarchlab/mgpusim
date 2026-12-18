package timingconfig

import (
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/simplebankedmemory"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
)

type cdnaTopology struct {
	model    string
	cdna4    bool
	cores    int
	lds      int
	freq     timing.Freq
	dramSize uint64
	hbmFreq  timing.Freq
	depth    int
}

func TestCDNATopology(t *testing.T) {
	for _, tc := range []cdnaTopology{
		{"mi300x", false, 304, 64 << 10, 1680 * timing.MHz, 4 * mem.GB, 580 * timing.MHz, 56},
		{"mi355x", true, 256, 160 << 10, 1875 * timing.MHz, 288 * mem.GB, 976562500, 94},
	} {
		t.Run(tc.model, func(t *testing.T) {
			checkCDNATopology(t, tc)
		})
	}
}

func checkCDNATopology(t *testing.T, tc cdnaTopology) {
	t.Helper()
	p := buildMigrationPlatform(t, tc.model, func(b Builder) Builder { return b.WithNumGPUs(1) })
	rt := p.driver.Resources.Runtime
	if rt.DeviceCUCount(1) != tc.cores || rt.DeviceIDByPAddr(tc.dramSize-1) != 0 ||
		rt.DeviceIDByPAddr(tc.dramSize) != 1 {
		t.Fatal("runtime CU count or device address range differs from preset")
	}
	cores, channels := 0, 0
	for _, c := range p.sim.Components() {
		switch m := c.(type) {
		case *cu.Comp:
			cores++
			if m.Spec.IsCDNA4 != tc.cdna4 || m.Spec.IsCDNA3 == tc.cdna4 ||
				m.Spec.LDSBytes != tc.lds || m.Spec.Freq != tc.freq {
				t.Fatalf("wrong resources for %s", m.Name())
			}
		case *simplebankedmemory.Comp:
			if !strings.Contains(m.Name(), ".HBM[") {
				continue
			}
			channels++
			if m.Spec.Freq != tc.hbmFreq || m.Spec.BankPipelineDepth != tc.depth {
				t.Fatalf("wrong HBM service rate or latency for %s", m.Name())
			}
		}
	}
	if cores != tc.cores || channels != 128 {
		t.Fatalf("%d CUs and %d HBM channels", cores, channels)
	}
}

func TestCDNAPlatformOverrides(t *testing.T) {
	pages := DefaultPageTableSpec()
	pages.Log2PageSize = 12
	base := MakeBuilder().WithMI300XMemoryBytes(8 * mem.GB).WithPageTable(pages)
	for _, model := range []string{"mi300x", "mi355x"} {
		b := base.WithGPUType(model)
		b.adjustConfigForGPUType()
		if b.gpuMemSize != 8*mem.GB || b.cpuMemSize != b.gpuMemSize || b.log2PageSize != 12 {
			t.Fatalf("%s did not preserve device range and page size overrides", model)
		}
	}
}

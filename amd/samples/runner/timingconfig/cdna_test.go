package timingconfig

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	"github.com/sarchlab/akita/v5/mem/cache/writethrough"
	"github.com/sarchlab/akita/v5/mem/simplebankedmemory"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp/hws"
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
	fills    int
	window   int
	sc1      int
}

func TestCDNATopology(t *testing.T) {
	for _, tc := range []cdnaTopology{
		{"mi300x", false, 304, 64 << 10, 1680 * timing.MHz, 4 * mem.GB, 580 * timing.MHz, 56, 44, 64, 128},
		{"mi355x", true, 256, 160 << 10, 1875 * timing.MHz, 288 * mem.GB, 976562500, 94, 512, 0, 0},
	} {
		t.Run(tc.model, func(t *testing.T) {
			checkCDNATopology(t, tc)
		})
	}
}

func checkCDNATopology(t *testing.T, tc cdnaTopology) {
	t.Helper()
	p := buildMigrationPlatform(t, tc.model, func(b Builder) Builder { return b.WithNumGPUs(1) })
	checkLaunchTiming(t, p, !tc.cdna4)
	rt := p.driver.Resources.Runtime
	if rt.DeviceCUCount(1) != tc.cores || rt.DeviceIDByPAddr(tc.dramSize-1) != 0 ||
		rt.DeviceIDByPAddr(tc.dramSize) != 1 {
		t.Fatal("runtime CU count or device address range differs from preset")
	}
	schedulers := make(map[int]bool)
	cores, channels, malls := 0, 0, 0
	for _, c := range p.sim.Components() {
		switch m := c.(type) {
		case *hws.Comp:
			checkScheduler(t, m, tc, schedulers)
		case *cu.Comp:
			cores++
			checkCUCacheTargets(t, m, tc.cdna4)
			if m.Spec.IsCDNA4 != tc.cdna4 || m.Spec.IsCDNA3 == tc.cdna4 ||
				m.Spec.LDSBytes != tc.lds || m.Spec.Freq != tc.freq || m.Spec.Texture.SC1ReadLimit != tc.sc1 {
				t.Fatalf("wrong resources for %s", m.Name())
			}
		case *writethrough.Comp:
			if !strings.Contains(m.Name(), ".MALL[") {
				continue
			}
			malls++
			if m.Spec.NumMSHREntries != tc.fills || m.Spec.DirIssueWindow != tc.window ||
				m.Spec.WritePolicy != "write-through" || m.Spec.MaxInFlightRequests != 512 {
				t.Fatalf("wrong MALL service or write policy for %s", m.Name())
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
	if len(schedulers) != 8 {
		t.Fatalf("got %d XCD schedulers, want 8", len(schedulers))
	}
	if cores != tc.cores || channels != 128 || malls != 128 {
		t.Fatalf("%d CUs, %d HBM channels and %d MALL slices", cores, channels, malls)
	}
}

func checkLaunchTiming(t *testing.T, p migrationPlatform, enabled bool) {
	t.Helper()
	spec := p.cps["GPU[1].CommandProcessor"].Spec
	if (p.driver.Spec.EventSyncDelay > 0) != enabled || spec.IdleAtDispatch != enabled ||
		(spec.LongIdleExitCycles > 0) != enabled || (spec.SystemFenceCycles > 0) != enabled {
		t.Fatal("unexpected MI300X launch timing configuration")
	}
}

func checkScheduler(t *testing.T, m *hws.Comp, tc cdnaTopology, schedulers map[int]bool) {
	t.Helper()
	s := m.Spec
	if schedulers[s.Die] || s.NumDies != 8 || s.NumACEs != 4 || s.QueuesPerACE != 8 ||
		len(s.CUs) != tc.cores/8 || s.Freq != tc.freq {
		t.Fatalf("unexpected HWS topology for %s", m.Name())
	}
	schedulers[s.Die] = true

	// KFD cache siblings in HWS issue order. Engines 0 and 3 each end
	// with one active CU. MI355X uses uniform pairs and the flat cursor.
	widths := []int{2, 2, 2, 2, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 2, 2, 2, 2, 2}
	engines := []int{9, 10, 9, 10}
	if tc.cdna4 {
		widths = slices.Repeat([]int{2}, 16)
		engines = nil
	}
	if !slices.Equal(s.CUsPerSE, engines) {
		t.Fatalf("%s: CUs per SE %v, want %v", m.Name(), s.CUsPerSE, engines)
	}
	index := 0
	for local, width := range widths {
		array := s.Die*len(widths) + local
		for i := range width {
			want := fmt.Sprintf("GPU[1].SA[%d].CU[%d].Top", array, i)
			if got := s.CUs[index].Port; string(got) != want {
				t.Fatalf("%s: CU %d dispatches to %s, want %s", m.Name(), index, got, want)
			}
			index++
		}
	}
}

func checkCUCacheTargets(t *testing.T, c *cu.Comp, cdna4 bool) {
	t.Helper()
	array, _, _ := strings.Cut(c.Name(), ".CU[")
	instruction := array + ".L1ICache.Top"
	if cdna4 {
		instruction = array + ".L1IROB.Top"
	}
	if string(c.Spec.InstMem) != instruction || string(c.Spec.ScalarMem) != array+".L1SROB.Top" {
		t.Fatalf("%s: unexpected instruction/scalar destinations %s, %s", c.Name(), c.Spec.InstMem, c.Spec.ScalarMem)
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

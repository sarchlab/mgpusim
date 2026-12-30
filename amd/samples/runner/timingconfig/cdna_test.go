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
	"github.com/sarchlab/mgpusim/v5/amd/timing/cp"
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
	checkCPHistory(t, p, false)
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

func checkScheduler(t *testing.T, m *hws.Comp, tc cdnaTopology, schedulers map[int]bool) {
	t.Helper()
	s := m.Spec
	if schedulers[s.Die] || s.NumDies != 8 || s.NumACEs != 4 || s.QueuesPerACE != 8 ||
		len(s.CUs) != tc.cores/8 || s.Freq != tc.freq {
		t.Fatalf("unexpected HWS topology for %s", m.Name())
	}
	schedulers[s.Die] = true
	if hasXCDDelays(s) {
		t.Fatal("XCD timing must be opt-in")
	}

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

func hasXCDDelays(s hws.Spec) bool {
	return s.ScopedStartup || s.AgentNS != (hws.StartupProfile{}) || s.SystemNS != (hws.StartupProfile{}) ||
		s.FirstDelayNS != 0 || s.ReuseDelayNS != 0 || s.SwitchDelayNS != 0 || s.WakeDelayNS != 0
}

func checkCPHistory(t *testing.T, p migrationPlatform, enabled bool) {
	t.Helper()
	var want cp.XCDTiming
	if enabled {
		want = cp.XCDTiming{Pipes: 4, GlobalIdle: 130_000_000, LocalIdle: 125_000_000,
			Exit: []timing.VTimeInPicoSec{3_040_000, 1_829_250, 1_849_750, 1_938_625,
				1_618_375, 2_170_125, 1_788_750, 2_043_250}}
	}
	if len(p.cps) != 1 {
		t.Fatalf("got %d command processors, want 1", len(p.cps))
	}
	for _, c := range p.cps {
		if got := c.Spec.XCDTiming; got.Pipes != want.Pipes || got.GlobalIdle != want.GlobalIdle ||
			got.LocalIdle != want.LocalIdle || !slices.Equal(got.Exit, want.Exit) {
			t.Fatalf("%s: got XCD timing %+v, want %+v", c.Name(), got, want)
		}
	}
}

func TestMI300XPlacementOverride(t *testing.T) {
	var starts [8][4]int
	for xcd := range starts {
		starts[xcd] = [4]int{xcd, 4, 9, 6}
	}
	for _, model := range []string{"mi300x", "mi355x"} {
		p := buildMigrationPlatform(t, model, func(b Builder) Builder {
			return b.WithNumGPUs(1).WithMI300XPlacement(starts, true)
		})
		checkCPHistory(t, p, model == "mi300x")
		seen := make(map[int]bool)
		for _, c := range p.sim.Components() {
			m, ok := c.(*hws.Comp)
			if !ok {
				continue
			}
			s := m.Spec
			if s.Die < 0 || s.Die >= len(starts) || seen[s.Die] {
				t.Fatalf("%s: unexpected XCD %d", model, s.Die)
			}
			seen[s.Die] = true
			if model == "mi355x" {
				if len(s.FirstCU) != 0 || s.FirstSE != 0 || hasXCDDelays(s) {
					t.Fatal("MI300X placement changed MI355X")
				}
				continue
			}
			if s.FirstSE != 1 || !slices.Equal(s.FirstCU, []int{s.Die, 4, 6, 9}) {
				t.Fatalf("XCD %d initial rotation %+v", s.Die, s.FirstCU)
			}
			checkXCDProfile(t, s)
		}
		if len(seen) != len(starts) {
			t.Fatalf("%s: got %d XCD schedulers, want %d", model, len(seen), len(starts))
		}
	}
}

func checkXCDProfile(t *testing.T, s hws.Spec) {
	t.Helper()
	if !s.ScopedStartup {
		t.Fatal("missing acquire profiles")
	}
	if s.Die == 4 && (s.AgentNS != (hws.StartupProfile{Cold: 740, Reuse: 450, Switch: 630}) ||
		s.SystemNS != (hws.StartupProfile{Cold: 1600, Reuse: 1260, Switch: 1515})) {
		t.Fatalf("XCD 4 has incorrect acquire profiles: %+v %+v", s.AgentNS, s.SystemNS)
	}
	first := [8]uint64{2440, 0, 800, 1520, 1690, 1940, 1585, 860}
	reuse := [8]uint64{0, 10, 1160, 1140, 1770, 1750, 1535, 1500}
	switched := [8]uint64{3280, 0, 945, 1630, 1950, 2090, 1675, 980}
	if s.SwitchDelayNS != switched[s.Die] || s.WakeDelayNS != 5000 {
		t.Fatalf("wrong switch/wake delay on XCD %d", s.Die)
	}
	if s.FirstDelayNS != first[s.Die] || s.ReuseDelayNS != reuse[s.Die] {
		t.Fatalf("XCD %d first/reuse delays %d/%d ns, want %d/%d ns",
			s.Die, s.FirstDelayNS, s.ReuseDelayNS, first[s.Die], reuse[s.Die])
	}
}

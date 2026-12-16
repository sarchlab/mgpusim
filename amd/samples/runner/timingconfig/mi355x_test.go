package timingconfig

import (
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem/simplebankedmemory"
	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/amd/timing/cu"
)

func TestMI355XTopology(t *testing.T) {
	p := buildMigrationPlatform(t, "mi355x", func(b Builder) Builder { return b.WithNumGPUs(1) })
	cores, channels := 0, 0
	for _, c := range p.sim.Components() {
		switch m := c.(type) {
		case *cu.Comp:
			cores++
			if !m.Spec.IsCDNA4 || m.Spec.IsCDNA3 || m.Spec.LDSBytes != 160<<10 || m.Spec.Freq != 1875*timing.MHz {
				t.Fatalf("wrong MI355X resources for %s", m.Name())
			}
		case *simplebankedmemory.Comp:
			if !strings.Contains(m.Name(), ".HBM[") {
				continue
			}
			channels++
			if m.Spec.Freq != 976562500 || m.Spec.BankPipelineDepth != 94 {
				t.Fatal("wrong HBM service rate or latency")
			}
		}
	}
	if cores != 256 || channels != 128 {
		t.Fatalf("%d CUs and %d HBM channels", cores, channels)
	}
}

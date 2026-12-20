package shaderarray

import (
	"strings"
	"testing"

	"github.com/sarchlab/akita/v5/mem"
	simulation "github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/akita/v5/sim/messaging"
	"github.com/sarchlab/mgpusim/v5/amd/timing/instcache"
	"github.com/sarchlab/mgpusim/v5/amd/timing/vectortlb"
)

// An instruction cache of its own replaces the L1I behind the same ports and
// excludes the compute units' prefetch, which it does itself.
func TestShaderArrayBuildsItsInstructionCache(t *testing.T) {
	s := simulation.MakeBuilder().Build()
	t.Cleanup(func() { _ = s.Terminate() })
	mapper := &mem.AddressMapper{Destinations: []messaging.RemotePort{"L2.Top"}}
	b := MakeBuilder().WithSimulation(s).WithNumCUs(1).
		WithL1AddressMapper(mapper).WithL1TLBAddressMapper(mapper).WithInstBlockFetch(32, 2, 16)

	sa := b.WithInstructionCache(instcache.DefaultSpec()).Build("SA")
	if sa.InstCache == nil || sa.L1ICache != nil {
		t.Fatalf("instruction cache %v, L1I %v", sa.InstCache, sa.L1ICache)
	}
	top, bottom, control := sa.InstructionCachePorts()
	if top != sa.InstCache.Ports.Top || bottom != sa.InstCache.Ports.Bottom || control != sa.InstCache.Ports.Control {
		t.Fatal("the instruction cache ports are not those of the instruction cache")
	}
	if sa.InstCache.Spec.Freq != sa.CUs[0].Spec.Freq || sa.InstCache.Name() != "SA.L1ICache" ||
		sa.InstCache.Spec.Bottom.Find(0) != sa.L1IAT.Ports.Top.AsRemote() {
		t.Fatalf("instruction cache %s: %+v", sa.InstCache.Name(), sa.InstCache.Spec)
	}
	if sa.CUs[0].Spec.InstPrefetchLines != 0 || sa.L1IROB == nil {
		t.Fatal("the compute unit prefetches in front of a cache that reads ahead")
	}

	direct := b.WithInstructionCache(instcache.DefaultSpec()).WithDirectInstFetch(true).Build("Direct")
	if direct.L1IROB != nil || direct.CUs[0].Spec.InstMem != direct.InstCache.Ports.Top.AsRemote() {
		t.Fatal("direct instruction fetch still uses a shared reorder buffer")
	}
	cause := buildPanic(t, func(b Builder) Builder {
		return b.WithInstBlockFetch(32, 2, 16).WithInstPrefetchLines(8).WithInstructionCache(instcache.DefaultSpec())
	})
	if msg, _ := cause.(string); !strings.Contains(msg, "excludes compute-unit prefetch") {
		t.Fatalf("the build panicked with %v", cause)
	}
}

// buildPanic builds a shader array with the configuration and returns what
// the build panicked with, or nil.
func buildPanic(t *testing.T, configure func(Builder) Builder) (cause any) {
	t.Helper()
	s := simulation.MakeBuilder().Build()
	t.Cleanup(func() { _ = s.Terminate() })
	mapper := &mem.AddressMapper{Destinations: []messaging.RemotePort{"L2.Top"}}
	b := MakeBuilder().WithSimulation(s).WithNumCUs(1).
		WithL1AddressMapper(mapper).WithL1TLBAddressMapper(mapper)

	defer func() { cause = recover() }()
	configure(b).Build("SA")

	return nil
}

// The shader array hands every fetch setting to its compute units, which
// reject the combinations that do not work instead of falling back to
// fetching whole lines.
func TestShaderArrayRejectsInvalidInstructionFetch(t *testing.T) {
	cases := []struct {
		name      string
		configure func(Builder) Builder
		want      string
	}{
		{"prefetch without block fetch", func(b Builder) Builder {
			return b.WithInstPrefetchLines(8)
		}, "require InstBlockByteSize"},
		{"negative block size", func(b Builder) Builder {
			return b.WithInstBlockFetch(-32, 2, 16)
		}, "must be non-negative"},
		{"direct instruction fetch without block fetch", func(b Builder) Builder {
			return b.WithInstructionCache(instcache.DefaultSpec()).WithDirectInstFetch(true)
		}, "requires block fetch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cause := buildPanic(t, c.configure)
			if msg, _ := cause.(string); !strings.Contains(msg, c.want) {
				t.Fatalf("the build panicked with %v, want a panic about %q", cause, c.want)
			}
		})
	}

	if cause := buildPanic(t, func(b Builder) Builder {
		return b.WithInstBlockFetch(32, 2, 16).WithInstPrefetchLines(8)
	}); cause != nil {
		t.Fatalf("a valid block-fetch configuration panicked: %v", cause)
	}
}

func TestOrderedVectorTLBWiring(t *testing.T) {
	sim := simulation.MakeBuilder().Build()
	t.Cleanup(func() { _ = sim.Terminate() })
	mapper := &mem.AddressMapper{Destinations: []messaging.RemotePort{"L2.Top"}}
	spec := vectortlb.DefaultSpec()
	sa := MakeBuilder().WithSimulation(sim).WithNumCUs(2).
		WithL1AddressMapper(mapper).WithL1TLBAddressMapper(mapper).WithVectorTLB(spec).Build("SA")
	if len(sa.VectorTLBs) != 2 || len(sa.L1VTLBs) != 0 {
		t.Fatal("expected only ordered vector TLBs")
	}
	for i, v := range sa.VectorTLBs {
		top, bottom, control := sa.VectorTLBPorts(i)
		if top != v.Ports.Top || bottom != v.Ports.Bottom || control != v.Ports.Control ||
			v.Spec.Bottom.Find(0) != "L2.Top" || v.Spec.Freq != sa.CUs[i].Spec.Freq {
			t.Fatalf("unexpected vector TLB wiring on CU %d", i)
		}
	}
}

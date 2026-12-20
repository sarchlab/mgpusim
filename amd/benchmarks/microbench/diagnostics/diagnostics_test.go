package diagnostics

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestObjectsAndLaunches(t *testing.T) {
	check := func(p Parameters, blocks, threads, outputWords int) {
		t.Helper()
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		l := p.launch()
		if l.blocks != blocks || l.threads != threads || l.outputWords != outputWords {
			t.Fatalf("%+v generated incorrect geometry %+v", p, l)
		}
		image, err := programs.ReadFile(p.Family + ".hsaco")
		if err != nil {
			t.Fatal(err)
		}
		k := insts.LoadKernelCodeObjectFromBytes(image, l.symbol)
		if k == nil || k.KernargSegmentByteSize != uint64(binary.Size(p.arguments(0, 0))) || k.KernargSegmentAlign != 8 {
			t.Fatalf("missing kernel or unexpected ABI for %s", l.symbol)
		}
		if p.Family == Fetch && k.Symbol.Value%4096 != 0 {
			t.Fatal("fetch code must start at a 4 KiB boundary")
		}
	}
	check(Parameters{Family: Fetch, Waves: 16, InterfererState: "hot"}, 1, 1024, 16)
	check(Parameters{Family: MemoryReturn, Mode: "wave", Path: "vector",
		Waves: 16, InterfererState: "hot"}, 1, 1024, 16)
	check(Parameters{Family: MemoryReturn, Mode: "group", Path: "scalar",
		Waves: 2, InterfererState: "cold"}, 2, 64, 16)
	check(Parameters{Family: MemoryReturn, Mode: "burst", Path: "vector",
		Waves: 1, InterfererState: "cold", ProbeLane: 1, ProbeLoads: 14}, 1, 64, 16)
	for _, dtype := range []string{"fp16", "bf16", "fp8"} {
		for _, chains := range []int{1, 4} {
			check(Parameters{Family: Matrix, Waves: 8, Instructions: 256, Dtype: dtype, Chains: chains}, 1, 512, 512*chains*4)
		}
	}
	for _, op := range []string{"load", "dec", "add"} {
		check(Parameters{Family: Service, Blocks: 1152, Sectors: 4, Operation: op,
			Iterations: 8, SpacingSectors: 1}, 1152, 64, 2304)
	}
	for _, init := range []string{"clean", "store", "dec"} {
		check(Parameters{Family: Polling, Blocks: 1024, Sectors: 64, Init: init, Iterations: 64}, 1024, 64, 2048)
	}
}

func TestReturnModes(t *testing.T) {
	p := Parameters{Family: MemoryReturn, Mode: "wave", Path: "vector",
		Waves: 2, ProbeLane: 32, ProbeLoads: 256, InterfererState: "cold"}
	check := func(lane, group uint32, a, b uint32) {
		t.Helper()
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		got := p.arguments(64, 128).(*returnArgs)
		if *got != (returnArgs{64, 128, uint32(p.ProbeLoads), lane, 1, group}) {
			t.Fatalf("bad kernargs %+v", got)
		}
		out := filled(16, ^uint32(0))
		out[0], out[1] = a, b
		data := returnData()
		if err := p.verify(data, out); err != nil {
			t.Fatal(err)
		}
		out[0]--
		if p.verify(data, out) == nil {
			t.Fatal("accepted incorrect interferer output")
		}
		out[0]++
		out[1]--
		if p.verify(data, out) == nil {
			t.Fatal("accepted incorrect probe or inactive slot")
		}
	}
	check(32, 0, 14016, 261112)
	p.Mode, p.Path, p.ProbeLane = "group", "scalar", 0
	check(0, 1, 14016, 268144)
	p.Mode, p.Path, p.ProbeLane, p.ProbeLoads, p.Waves = "burst", "vector", 1, 14, 1
	check(1, 0, 22747, ^uint32(0))
}

func TestReturnInputAndZeroLoadControl(t *testing.T) {
	data := returnData()
	for chain := range 3 {
		offset := uint32(chain * 16 * 128)
		for range 16 {
			offset = data[offset/4]
		}
		if offset != uint32(7000+chain*16) {
			t.Fatalf("bad chain %d endpoint %d", chain, offset)
		}
	}
	p := Parameters{Family: MemoryReturn, Mode: "wave", Path: "scalar", Waves: 2, InterfererState: "hot"}
	out := filled(16, ^uint32(0))
	out[0], out[1] = 14000, 1016
	if err := p.verify(data, out); err != nil {
		t.Fatal(err)
	}
	data[len(data)-1]++
	if p.verify(data, out) == nil {
		t.Fatal("accepted mutation of read-only input")
	}
}

func TestInvalidReturnModes(t *testing.T) {
	for _, p := range []Parameters{
		{Mode: "wave", Path: "vector", Waves: 2, ProbeLoads: 257},
		{Mode: "wave", Path: "scalar", Waves: 2, ProbeLane: 1},
		{Mode: "wave", Path: "vector", Waves: 4, ProbeLane: 1},
		{Mode: "wave", Path: "vector", Waves: 2, ProbeLane: 8},
		{Mode: "wave", Path: "vector", Waves: 3},
		{Mode: "group", Path: "vector", Waves: 2, ProbeLane: 1},
		{Mode: "group", Path: "vector", Waves: 4},
		{Mode: "burst", Path: "vector", Waves: 1, ProbeLoads: 15},
		{Mode: "burst", Path: "scalar", Waves: 1},
	} {
		p.Family, p.InterfererState = MemoryReturn, "hot"
		if p.Validate() == nil {
			t.Fatalf("accepted invalid %+v", p)
		}
	}
}

func TestInvalidLaunches(t *testing.T) {
	for _, p := range []Parameters{
		{Family: Fetch, Waves: 1, InterfererState: "cold"},
		{Family: Fetch, Waves: 2, InterfererState: "cold", ProbeIterations: -1},
		{Family: Matrix, Waves: 1, Dtype: "fp8", Chains: 1, Instructions: 15},
		{Family: Matrix, Waves: 1, Dtype: "fp8", Chains: 2, Instructions: 16},
		{Family: Service, Iterations: 8, Blocks: 1, Sectors: 4, Operation: "dec", StartSector: 253, SpacingSectors: 1},
		{Family: Polling, Iterations: 8, Blocks: 17, Sectors: 1, Init: "store"},
		{Family: Polling, Iterations: 8, Blocks: 17, Sectors: 1, Init: "dec"},
	} {
		if p.Validate() == nil {
			t.Fatalf("accepted invalid %+v", p)
		}
	}
}

func TestFetchConditionerAndProbe(t *testing.T) {
	p := Parameters{Family: Fetch, Waves: 2, InterfererState: "cold"}
	cold := []uint32{65536 + 32, 65536 + 1}
	if err := p.verify(nil, cold); err != nil {
		t.Fatal(err)
	}
	p.InterfererState = "hot"
	if p.verify(nil, cold) == nil {
		t.Fatal("accepted the wrong conditioning chain")
	}
	cold[0] = 32
	cold[1]++
	if p.verify(nil, cold) == nil {
		t.Fatal("accepted excess probe iterations")
	}
}

func TestMFMAAccumulatorVerification(t *testing.T) {
	p := Parameters{Family: Matrix, Waves: 1, Dtype: "fp8", Chains: 4, Instructions: 64}
	out := make([]uint32, p.launch().outputWords)
	for i := range out {
		out[i] = math.Float32bits(512)
	}
	if err := p.verify(nil, out); err != nil {
		t.Fatal(err)
	}
	out[len(out)-1] = math.Float32bits(256)
	if p.verify(nil, out) == nil {
		t.Fatal("accepted a wrong element in the last accumulator")
	}
}

func TestScalarReturnsAcrossSectors(t *testing.T) {
	p := Parameters{Family: Service, Iterations: 1, Blocks: 17, Sectors: 2, Operation: "dec",
		StartSector: 3, SpacingSectors: 4}
	data := make([]uint32, dataWords)
	for i := range data {
		data[i] = seed
	}
	data[48] -= 16
	data[112]--
	var out []uint32
	for i := 0; i < 16; i++ {
		out = append(out, 48, seed-15+uint32(i))
	}
	out = append(out, 112, seed)
	if err := p.verify(data, out); err != nil {
		t.Fatal(err)
	}
	data[0]--
	if p.verify(data, out) == nil {
		t.Fatal("accepted a modified padding word")
	}
	data[0]++
	out[1]++
	out[33]--
	if p.verify(data, out) == nil {
		t.Fatal("accepted equal total with incorrect per-address sums")
	}
}

func TestPollingAfterDecrement(t *testing.T) {
	p := Parameters{Family: Polling, Iterations: 8, Blocks: 1, Sectors: 1, Init: "dec"}
	data := make([]uint32, dataWords)
	for i := range data {
		data[i] = seed
	}
	data[0]--
	out := []uint32{0, (seed - 1) * 8}
	if err := p.verify(data, out); err != nil {
		t.Fatal(err)
	}
	out[1] += 8
	if p.verify(data, out) == nil {
		t.Fatal("accepted stale polls")
	}
}

func TestPollingAfterStore(t *testing.T) {
	p := Parameters{Family: Polling, Iterations: 8, Blocks: 1, Sectors: 1, Init: "store"}
	if p.initialWord() != seed+1 {
		t.Fatal("polling data must differ from the stored word")
	}
	data := make([]uint32, dataWords)
	for i := range data {
		data[i] = seed + 1
	}
	out := []uint32{0, seed * 8}
	if p.verify(data, out) == nil {
		t.Fatal("accepted a missing store")
	}
	data[0] = seed
	if err := p.verify(data, out); err != nil {
		t.Fatal(err)
	}
	data[1] = seed
	if p.verify(data, out) == nil {
		t.Fatal("accepted a store outside the addressed word")
	}
}

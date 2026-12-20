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

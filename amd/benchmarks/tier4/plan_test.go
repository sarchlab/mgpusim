package tier4

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/sarchlab/akita/v5/sim"
	"github.com/sarchlab/mgpusim/v5/amd/arch"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem"
)

// Exercise the launch ABI in CI with the repository's existing gfx942 vector
// add image. The measured DSL kernels are in a separate checksum-pinned archive.
func vectorFixture(t *testing.T) (string, plan) {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"images", "catalog"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	image, err := os.ReadFile("../amdappsdk/vectoradd/kernels.hsaco")
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(image))
	if err := os.WriteFile(filepath.Join(dir, "images", digest+".co"), image, 0600); err != nil {
		t.Fatal(err)
	}
	const n = 128
	values := &Expectation{}
	for i := range n {
		values.Indices = append(values.Indices, i)
		values.Values = append(values.Values, float64(librarydata.Value(i, 1)+librarydata.Value(i, 2)))
	}
	args := make([]byte, 32)
	binary.LittleEndian.PutUint32(args[24:], n)
	binary.LittleEndian.PutUint32(args[28:], 1)
	code := librarykernel.Launch{
		Kernel: "_Z15vectoradd_floatPfPKfS1_ii", ObjectSHA256: digest,
		Grid: [3]uint32{n, 1, 1}, Workgroup: [3]uint16{64, 1, 1}, Args: args,
		Pointers: []librarykernel.Pointer{{Buffer: "out"}, {Offset: 8, Buffer: "a"}, {Offset: 16, Buffer: "b"}},
	}
	p := plan{ID: 0, DSL: "fixture", Op: "vector_add", Size: n,
		Launches: []launch{{Launch: code, Implicit: true}},
		Buffers: []buffer{
			{Name: "a", Role: "input", DType: "fp32", Elements: n, Seed: 1},
			{Name: "b", Role: "input", DType: "fp32", Elements: n, Seed: 2},
			{Name: "out", Role: "output", DType: "fp32", Elements: n, Expected: values},
		}}
	return dir, p
}

func writePlan(t *testing.T, dir string, p plan) string {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "catalog", "0.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func TestVectorLaunch(t *testing.T) {
	dir, p := vectorFixture(t)
	s := sim.MakeBuilder().Build()
	rt := emusystem.MakeBuilder().WithSimulation(s).WithNumGPUs(1).WithArchitecture(arch.CDNA3).Build()
	b := NewBenchmark(rt)
	b.Catalog = dir
	b.PlanSHA256 = writePlan(t, dir, p)
	b.Arch = arch.CDNA3
	b.SelectGPU([]int{1})
	b.SetVerification(true)
	r := runner.New(s, rt)
	r.AddBenchmark(b)
	if err := s.Initialize(); err != nil {
		t.Fatal(err)
	}
	defer s.Terminate()
	if _, err := r.Step(); err != nil {
		t.Fatal(err)
	}
	if len(b.Results) != 1 || b.Phase != 1 {
		t.Fatal("did not submit output")
	}
	var checkpoint bytes.Buffer
	if err := b.SaveCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	b.Results = nil
	if err := b.LoadCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	if len(b.Results) != 1 || len(b.Results[0].Expected.Indices) != 128 {
		t.Fatal("incomplete checkpoint")
	}
	if err := r.Run(); err != nil {
		t.Fatal(err)
	}
}

func TestBadPlan(t *testing.T) {
	for name, mutate := range map[string]func(*plan){
		"size":        func(p *plan) { p.Buffers[0].Elements = -1 },
		"duplicate":   func(p *plan) { p.Buffers[0].Name = "b" },
		"bad pointer": func(p *plan) { p.Launches[0].Pointers[0].Addend = 512 },
		"raw pointer": func(p *plan) { p.Launches[0].Args[8] = 1 },
		"no output":   func(p *plan) { p.Buffers[2].Expected = nil },
		"wrong index": func(p *plan) { p.Buffers[2].Expected.Indices[0] = 128 },
		"wrong case":  func(p *plan) { p.ID = 1 },
		"wrong grid":  func(p *plan) { p.Launches[0].Grid[0] = 127 },
	} {
		t.Run(name, func(t *testing.T) {
			dir, p := vectorFixture(t)
			writePlan(t, dir, p)
			if _, err := readPlan(dir, 0, "mismatch"); err == nil {
				t.Fatal("expected hash error")
			}
			mutate(&p)
			if _, err := readPlan(dir, 0, writePlan(t, dir, p)); err == nil {
				t.Fatal("accepted invalid plan")
			}
		})
	}
}

func TestVerification(t *testing.T) {
	r := Result{DType: "fp32", Expected: Expectation{Indices: []int{0}, Values: []float64{2}, Atol: 0.01, Rtol: 0.05}}
	for _, v := range []float32{0, 1, 2.12, float32(math.Inf(1)), float32(math.NaN())} {
		if err := r.verify(binary.LittleEndian.AppendUint32(nil, math.Float32bits(v))); err == nil {
			t.Fatalf("accepted %g", v)
		}
	}
	if err := r.verify(binary.LittleEndian.AppendUint32(nil, math.Float32bits(2.1))); err != nil {
		t.Fatal(err)
	}
}

// The published archive is optional for ordinary source-only unit tests.
func TestCatalogBindings(t *testing.T) {
	dir := os.Getenv("TIER4_CATALOG")
	if dir == "" {
		t.Skip("set TIER4_CATALOG to test all published launch plans")
	}
	for id := range 2692 {
		p, err := readPlan(dir, id, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range p.Launches {
			if _, err := l.Code(filepath.Join(dir, "images")); err != nil {
				t.Fatalf("case %d: %v", id, err)
			}
		}
	}
}

func TestUnsampledNonFinite(t *testing.T) {
	for dtype, raw := range map[string][]byte{
		"fp16": {0, 0, 0, 0x7c},
		"bf16": {0, 0, 0xc0, 0xff},
		"fp32": {0, 0, 0, 0, 0, 0, 0x80, 0x7f},
	} {
		r := Result{DType: dtype, Expected: Expectation{Indices: []int{0}, Values: []float64{0}}}
		if err := r.verify(raw); err == nil {
			t.Fatalf("%s: accepted a non-finite value outside sampled indices", dtype)
		}
	}
}

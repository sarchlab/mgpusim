package tier5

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
	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarykernel"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner/emusystem"
)

// This ABI fixture uses the existing gfx942 vector add kernel for three
// dependent operations per step. It tests the host without a model download.
func fixture(t *testing.T) (string, plan) {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"images", "plans", "inputs", "expected"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	image, err := os.ReadFile("../amdappsdk/vectoradd/kernels.hsaco")
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(image))
	write(t, dir, "images/"+digest+".co", image)
	c, err := (Parameters{"tinystories_inference", 260000, "fp16", 1, 16}).lookup()
	if err != nil {
		t.Fatal(err)
	}
	// The first float32 viewed as two half logits is [1, -1.875].
	// Adding the second cancels the first to produce token ID 0.
	values := binary.LittleEndian.AppendUint32(nil, 0xbf803c00)
	values = binary.LittleEndian.AppendUint32(values, 0x3f803c00)
	w := write(t, dir, "inputs/w", values)
	in := write(t, dir, "inputs/p", make([]byte, 64))
	p := plan{caseSpec: c, Buffers: []buffer{
		{Name: "weights", Bytes: 8, File: "inputs/w", SHA256: w},
		{Name: "prompt", Bytes: 64, File: "inputs/p", SHA256: in},
		{Name: "kv", Bytes: 4},
		{Name: "tokens", Bytes: 4 * c.Generated, Zero: true},
		{Name: "logits", Bytes: 2 * c.Generated * c.Vocab, Zero: true},
	}}
	for i := range c.Generated {
		p.Launches = append(p.Launches, fixtureStep(t, i, digest)...)
	}
	return dir, p
}

func write(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func fixtureStep(t *testing.T, step int, digest string) []launch {
	t.Helper()
	ref := func(name string, addend int) librarykernel.Pointer {
		return librarykernel.Pointer{Buffer: name, Addend: uint64(addend)}
	}
	add := func(op string, dst, a, b librarykernel.Pointer) launch {
		a.Offset, b.Offset = 8, 16
		code := librarykernel.Launch{
			Kernel: "_Z15vectoradd_floatPfPKfS1_ii", ObjectSHA256: digest,
			Grid: [3]uint32{64, 1, 1}, Workgroup: [3]uint16{64, 1, 1},
			Args: make([]byte, 32), Pointers: []librarykernel.Pointer{dst, a, b},
		}
		binary.LittleEndian.PutUint32(code.Args[24:], 1)
		binary.LittleEndian.PutUint32(code.Args[28:], 1)
		if err := code.AddImplicitDimensions(); err != nil {
			t.Fatal(err)
		}
		return launch{Launch: code, Op: op, Step: step}
	}
	input := ref("prompt", 0)
	if step > 0 {
		input = ref("tokens", 4*(step-1))
	}
	kv, row := ref("kv", 0), ref("logits", 1024*step)
	return []launch{
		add("embed", kv, ref("weights", 0), input),
		add("second", row, kv, input),
		add("argmax", ref("tokens", 4*step), row, ref("weights", 4)),
	}
}

func TestHostExecution(t *testing.T) {
	dir, p := fixture(t)
	// The two-step functional mode must not load any later kernel.
	p.Launches[6].ObjectSHA256 = fmt.Sprintf("%064x", 0)
	planData, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	s := sim.MakeBuilder().Build()
	rt := emusystem.MakeBuilder().WithSimulation(s).WithNumGPUs(1).WithArchitecture(arch.CDNA3).Build()
	b := NewBenchmark(rt)
	b.Bundle, b.Arch, b.Parameters, b.TokenLimit = dir, arch.CDNA3, p.Parameters, 2
	b.PlanSHA256 = write(t, dir, "plans/0.json", planData)
	b.ExpectedSHA256 = write(t, dir, "expected/0.json",
		[]byte(`{"tokens":[0,0,0,0,0,0,0,0],"maxima":[1,1,1,1,1,1,1,1]}`))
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
	var checkpoint bytes.Buffer
	if err := b.SaveCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	b.Expected = Expectation{}
	if err := b.LoadCheckpoint(&checkpoint); err != nil {
		t.Fatal(err)
	}
	if len(b.Expected.Tokens) != 8 || len(b.Tokens) != 2 || b.Phase != 1 {
		t.Fatal("incomplete saved continuation")
	}
	if err := r.Run(); err != nil {
		t.Fatal(err)
	}
}

func TestRejectBadPlan(t *testing.T) {
	for name, mutate := range map[string]func(*plan){
		"missing step":      func(p *plan) { p.Launches = p.Launches[:len(p.Launches)-1] },
		"kv":                func(p *plan) { p.Buffers[2].Name = "scratch" },
		"output":            func(p *plan) { p.Buffers[4].Bytes-- },
		"geometry":          func(p *plan) { p.Launches[0].Grid[0]-- },
		"outside":           func(p *plan) { p.Launches[0].Pointers[1].Addend = 8 },
		"activation file":   func(p *plan) { p.Buffers[4].File = "logits" },
		"wrong token step":  func(p *plan) { p.Launches[6].Pointers[2].Addend = 0 },
		"wrong logits step": func(p *plan) { p.Launches[5].Pointers[1].Addend = 0 },
		"no decode input": func(p *plan) {
			p.Launches[3].Pointers[2].Buffer = "kv"
			p.Launches[4].Pointers[2].Buffer = "kv"
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, p := fixture(t)
			mutate(&p)
			if p.validate() == nil {
				t.Fatal("accepted malformed plan")
			}
		})
	}
}

func TestVerifyEveryLogitAndFirstMaximum(t *testing.T) {
	for _, precision := range []string{"fp16", "bf16", "fp8"} {
		b := &Benchmark{State: &State{
			Parameters: Parameters{Precision: precision, Batch: 1}, Vocab: 3, Tokens: []int32{1},
			Expected: Expectation{Tokens: []int32{1}, Maxima: []float64{1}},
		}}
		row := []byte{0, 0, 128, 0x3f, 128, 0x3f}
		if precision == "fp16" {
			row = []byte{0, 0, 0, 0x3c, 0, 0x3c}
		}
		if err := b.verify(row); err != nil {
			t.Fatal(err)
		}
		b.Tokens[0] = 2
		if b.verify(row) == nil {
			t.Fatal("accepted later maximum")
		}
		b.Tokens[0], b.Expected.Tokens[0] = 1, 2
		if err := b.verify(row); err != nil {
			t.Fatalf("rejected a tie: %v", err)
		}
		b.Expected.Tokens[0] = 0
		if b.verify(row) == nil {
			t.Fatal("accepted a reference token far below the maximum")
		}
		b.Expected.Tokens[0], b.Expected.Maxima[0] = 1, 2
		if b.verify(row) == nil {
			t.Fatal("accepted wrong hardware score")
		}
		b.Expected.Maxima[0], row[4], row[5] = 1, 0xff, 0xff
		if b.verify(row) == nil {
			t.Fatal("accepted non-finite logit")
		}
	}
}

func TestVerifyScoreLimits(t *testing.T) {
	for _, tc := range []struct {
		precision  string
		one        []byte
		each, mean float64
	}{
		{"fp16", []byte{0, 0x3c}, 0.01, 0.003},
		{"bf16", []byte{128, 0x3f}, 0.05, 0.015},
		{"fp8", []byte{128, 0x3f}, 0.1, 0.035},
	} {
		const steps = 8
		// verify compares a simulated score of 1 per step with hardware scores
		// that are off by the given relative errors.
		verify := func(relative ...float64) error {
			b := &Benchmark{State: &State{
				Parameters: Parameters{Precision: tc.precision, Batch: 1}, Vocab: 1, Tokens: make([]int32, steps),
				Expected: Expectation{Tokens: make([]int32, steps), Maxima: make([]float64, steps)},
			}}
			for i := range steps {
				e := relative[i%len(relative)]
				b.Expected.Maxima[i] = (1 + e) / (1 - e)
			}
			return b.verify(bytes.Repeat(tc.one, steps))
		}
		// A single error barely moves the mean.
		if err := verify(0.99*tc.each, 0, 0, 0, 0, 0, 0, 0); err != nil {
			t.Errorf("%s: rejected one error below the limit: %v", tc.precision, err)
		}
		if verify(1.01*tc.each, 0, 0, 0, 0, 0, 0, 0) == nil {
			t.Errorf("%s: accepted one error above the limit", tc.precision)
		}
		if err := verify(0.99 * tc.mean); err != nil {
			t.Errorf("%s: rejected a mean error below the limit: %v", tc.precision, err)
		}
		if verify(1.01*tc.mean) == nil {
			t.Errorf("%s: accepted a mean error above the limit", tc.precision)
		}
	}
}

func TestVerifyTokenDivergence(t *testing.T) {
	// Each row holds the scores of tokens 0 and 1. The hardware always selects
	// token 1 with score 1, except where far replaces that score.
	const far = 50
	nan := math.NaN()
	for _, tc := range []struct {
		name   string
		batch  int
		logits [][2]float64
		tokens []int32
		maxima []float64
		ok     bool
	}{
		{"near tie", 1, [][2]float64{{1.0625, 1}}, []int32{0}, []float64{1}, true},
		{"gap above limit", 1, [][2]float64{{1.125, 1}}, []int32{0}, []float64{1}, false},
		{"same history", 1, [][2]float64{{0, 1}, {0, 1}}, []int32{1, 1}, []float64{1, far}, false},
		{"later steps of a diverged row", 1,
			[][2]float64{{1.0625, 1}, {0, 1}, {3, 1}}, []int32{0, 1, 0}, []float64{1, far, far}, true},
		{"non-finite logit after divergence", 1,
			[][2]float64{{1.0625, 1}, {nan, 1}}, []int32{0, 1}, []float64{1, far}, false},
		{"wrong GPU token after divergence", 1,
			[][2]float64{{1.0625, 1}, {0, 1}}, []int32{0, 0}, []float64{1, far}, false},
		{"only the diverged row leaves", 2,
			[][2]float64{{1.0625, 1}, {0, 1}, {0, 1}, {0, 1}}, []int32{0, 1, 1, 1}, []float64{1, 1, far, 1}, true},
		{"other row after divergence", 2,
			[][2]float64{{1.0625, 1}, {0, 1}, {0, 1}, {0, 1}}, []int32{0, 1, 1, 1}, []float64{1, 1, 1, far}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &Benchmark{State: &State{
				Parameters: Parameters{Precision: "bf16", Batch: tc.batch}, Vocab: 2, Tokens: tc.tokens,
				Expected: Expectation{Maxima: tc.maxima},
			}}
			var raw []byte
			for _, row := range tc.logits {
				b.Expected.Tokens = append(b.Expected.Tokens, 1)
				for _, score := range row {
					raw = binary.LittleEndian.AppendUint16(raw, uint16(math.Float32bits(float32(score))>>16))
				}
			}
			if err := b.verify(raw); (err == nil) != tc.ok {
				t.Fatalf("got error %v, want accepted = %v", err, tc.ok)
			}
		})
	}
}

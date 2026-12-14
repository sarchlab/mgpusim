package hipblaslt

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/internal/librarydata"
)

//go:embed cases.tsv
var cases string

func TestSuite(t *testing.T) {
	seen := map[Parameters]bool{}
	series := map[Parameters]int{}
	var fp8, fp32 int
	for _, line := range strings.Split(strings.TrimSpace(cases), "\n")[1:] {
		var p Parameters
		_, err := fmt.Sscan(line, &p.Size, &p.Shape, &p.DType, &p.Transpose, &p.Epilogue, &p.BatchCount)
		if err != nil || p.Validate() != nil || seen[p] {
			t.Fatalf("invalid or duplicate row %q", line)
		}
		m, n, k := p.dimensions()
		if m <= 0 || n <= 0 || k <= 0 || p.resultBytes() != m*n*librarydata.ByteWidth(p.outputType())*p.BatchCount {
			t.Fatalf("invalid shape %+v", p)
		}
		if p.DType == "fp8" {
			if p.Transpose != "NT" || p.outputType() != "fp16" || p.Epilogue != "none" {
				t.Fatal(p)
			}
			fp8++
		}
		if p.DType == "fp32" {
			fp32++
		}
		seen[p] = true
		p.Size = 0
		series[p]++
	}
	if len(seen) != 980 || len(series) != 56 || fp8 != 98 || fp32 != 126 {
		t.Fatalf("%d cases in %d series, %d fp8 %d fp32", len(seen), len(series), fp8, fp32)
	}
	for _, bad := range []Parameters{
		{64, "square", "fp8", "NN", "none", 1},
		{64, "square", "fp16", "NN", "bias", 1},
		{64, "projection", "fp32", "NN", "none", 1},
		{48, "qk", "bf16", "NT", "none", 2},
		{512, "square", "fp16", "NN", "none", 32},
	} {
		if bad.Validate() == nil {
			t.Errorf("accepted invalid case %+v", bad)
		}
	}
}

func TestLogicalReference(t *testing.T) {
	for _, c := range []struct {
		p         Parameters
		b, r, col int
		want      float64
	}{
		{Parameters{64, "square", "fp16", "NN", "none", 1}, 0, 0, 0, .23828125},
		{Parameters{64, "square", "bf16", "TN", "none", 1}, 0, 2, 6, -1.390625},
		{Parameters{32, "qk", "fp16", "NT", "none", 8}, 7, 15, 20, -.27734375},
		{Parameters{32, "pv", "fp16", "NN", "none", 32}, 31, 18, 65, .0234375},
		{Parameters{1, "ffn_up", "fp16", "NN", "bias", 1}, 0, 0, 17, 12.44921875},
	} {
		if got := c.p.reference(c.b, c.r, c.col); got != c.want {
			t.Errorf("%+v: got %g", c, got)
		}
	}
}

func TestVerify(t *testing.T) {
	p := Parameters{64, "square", "fp32", "NN", "none", 1}
	data := make([]byte, p.resultBytes())
	for r := range 64 {
		for c := range 64 {
			binary.LittleEndian.PutUint32(data[4*(r*64+c):], math.Float32bits(float32(p.reference(0, r, c))))
		}
	}
	if err := p.verify(data); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(data[4*(17*64+29):], 0x7fc00000)
	if err := p.verify(data); err == nil {
		t.Fatal("accepted NaN")
	}
}

package atomicops

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/sarchlab/mgpusim/v5/amd/insts"
)

func TestGeometryAndKernels(t *testing.T) {
	symbols := map[string]bool{}
	cases := 0
	for _, op := range []string{"atomicAdd", "atomicMin", "atomicCAS"} {
		for _, dtype := range []string{"fp32", "uint32"} {
			for _, ret := range []bool{false, true} {
				p := Parameters{Op: op, DataType: dtype, ReturnValue: ret, Threads: 256, Sharing: 1, Pattern: "shared"}
				cases += countShapes(t, p)
				if p.Op == "atomicCAS" && !ret || p.Op != "atomicAdd" && dtype == "fp32" {
					continue
				}
				name := p.symbol()
				co := insts.LoadKernelCodeObjectFromBytes(object, name)
				if co == nil || co.KernargSegmentByteSize != 288 || symbols[name] {
					t.Fatalf("bad or duplicate kernel %s", name)
				}
				symbols[name] = true
			}
		}
	}
	if cases != 441 || len(symbols) != 7 || binary.Size(kernelArgs{}) != 28 {
		t.Fatalf("got %d cases, %d kernels, %d explicit bytes", cases, len(symbols), binary.Size(kernelArgs{}))
	}
}

func countShapes(t *testing.T, p Parameters) int {
	t.Helper()
	n := 0
	for _, p.Ops = range []int{8, 64, 512} {
		for _, p.Blocks = range []int{1, 512, 4096} {
			for _, p.Pattern = range []string{"shared", "private", "grouped", "strided"} {
				for _, p.Stride = range []int{0, 4, 16, 64, 128} {
					for _, p.Sharing = range []int{1, 2, 8, 64} {
						if p.Validate() == nil {
							n++
						}
					}
				}
			}
		}
	}
	return n
}

func TestStridedReturnsAndPadding(t *testing.T) {
	p := Parameters{Op: "atomicMin", DataType: "uint32", ReturnValue: true, Threads: 256, Blocks: 1,
		Ops: 8, Pattern: "strided", Stride: 16, Sharing: 1}
	c := make([]uint32, p.counterWords())
	r := make([]uint32, p.numThreads())
	for i := range c {
		if i%4 != 0 {
			c[i] = math.MaxUint32
		}
	}
	for i := range r {
		r[i] = math.MaxUint32
	}
	if err := p.verify(c, r); err != nil {
		t.Fatal(err)
	}
	c[3] = 0
	if p.verify(c, r) == nil {
		t.Fatal("accepted overwritten padding")
	}
	c[3] = math.MaxUint32
	r[2] = 0xa5a5a5a5
	if p.verify(c, r) == nil {
		t.Fatal("accepted unwritten result")
	}
}

func TestGroupedCAS(t *testing.T) {
	p := Parameters{Op: "atomicCAS", DataType: "uint32", ReturnValue: true, Threads: 256, Blocks: 512,
		Ops: 8, Pattern: "grouped", Stride: 4, Sharing: 8}
	c := make([]uint32, p.counterWords())
	r := make([]uint32, p.numThreads())
	for i := range c {
		c[i] = 8
	}
	for i := range r {
		r[i] = 1
	}
	r[0], r[256] = 0, 2
	if err := p.verify(c, r); err != nil {
		t.Fatal(err)
	}
	r[256], r[257] = 1, 2
	if p.verify(c, r) == nil {
		t.Fatal("accepted successes from a different counter")
	}
	r[257], r[256], c[0] = 1, 9, 15
	if p.verify(c, r) == nil {
		t.Fatal("accepted nine successes in eight attempts")
	}
}

func TestF32Saturation(t *testing.T) {
	p := Parameters{Op: "atomicAdd", DataType: "fp32", ReturnValue: true, Ops: 512}
	// 2^29 increments, with the old value pinned to 2^24 for the final 2^29-2^24.
	if err := p.checkWord(math.Float32bits(1<<24), 0xff800000, 1<<20); err != nil {
		t.Fatal(err)
	}
	if p.checkWord(math.Float32bits(1<<29), 0xff800000, 1<<20) == nil {
		t.Fatal("accepted unsaturated sum")
	}
	if p.checkWord(math.Float32bits(1<<24), 1, 1<<20) == nil {
		t.Fatal("accepted incorrect checksum")
	}
}

package runner_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/nvidia/platform"
	"github.com/sarchlab/mgpusim/v5/nvidia/runner"
)

const traceHeader = `-kernel name = _Z4testv
-kernel id = 1
-grid dim = (1,1,1)
-block dim = (%d,1,1)
-shmem = 4096
-nregs = 16
-binary version = 90
-cuda stream id = 0
-shmem base_addr = 0x00007efb00000000
-local mem base_addr = 0x00007efa15000000
-nvbit version = 1.7.4
-accelsim tracer version = 5
-enable lineinfo = 0

#traces format = see extractInst in nvidia/trace/reader.go

#BEGIN_TB

thread block = 0,0,0

`

// writeTrace writes a one-block kernel whose warps run the given
// instruction lines (without PCs), and returns its directory.
func writeTrace(t *testing.T, warps [][]string) string {
	t.Helper()

	masked := make([][]string, len(warps))
	for w, insts := range warps {
		for _, inst := range insts {
			masked[w] = append(masked[w], "ffffffff "+inst)
		}
	}

	return writeMaskedTrace(t, masked)
}

// writeMaskedTrace is writeTrace for instruction lines that start with their
// active mask.
func writeMaskedTrace(t *testing.T, warps [][]string) string {
	t.Helper()

	dir := t.TempDir()

	var b strings.Builder

	fmt.Fprintf(&b, traceHeader, 32*len(warps))

	for w, insts := range warps {
		fmt.Fprintf(&b, "warp = %d\ninsts = %d\n", w, len(insts)+1)

		for i, inst := range insts {
			fmt.Fprintf(&b, "%04x %s\n", i*16, inst)
		}

		fmt.Fprintf(&b, "%04x ffffffff 0 EXIT 0 0 0\n\n", len(insts)*16)
	}

	b.WriteString("#END_TB\n")

	if err := os.WriteFile(filepath.Join(dir, "kernel-1.traceg"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "kernelslist.g"), []byte("kernel-1.traceg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	return dir
}

func simCycles(t *testing.T, dir string) uint64 {
	t.Helper()

	d := platform.H100()
	d.LaunchOverheadLatency = 5

	result, err := runner.Run(runner.Options{TraceDir: dir, Device: d})
	if err != nil {
		t.Fatal(err)
	}

	return result.Cycles()
}

// chain returns n dependent integer adds (each reads the previous result).
func chain(n int) []string {
	insts := make([]string, n)
	for i := range insts {
		insts[i] = "1 R1 IMAD 2 R1 R1 0 0"
	}

	return insts
}

// A warp that reaches BAR.SYNC first waits for the slower warp of its block,
// so work after the barrier starts only when both warps have arrived.
func TestBarrierWaitsForTheWholeBlock(t *testing.T) {
	bar := "0 BAR.SYNC.DEFER_BLOCKING 0 0 0"
	n := 300

	before := append(chain(n), bar)             // slow, then barrier
	after := append([]string{bar}, chain(n)...) // barrier, then slow

	withBarrier := simCycles(t, writeTrace(t, [][]string{before, after}))
	alone := simCycles(t, writeTrace(t, [][]string{chain(n)}))

	// The second warp's chain cannot start before the first warp's ends.
	if withBarrier < 2*alone*9/10 {
		t.Fatalf("with a barrier the block took %d cycles; one chain alone takes %d, "+
			"so the warps did not wait for each other", withBarrier, alone)
	}
}

// Shared-memory accesses stay on the SM (far below an L2 round trip) and a
// 32-way bank conflict makes each take 32 bank cycles.
func TestSharedMemoryLatencyAndBankConflicts(t *testing.T) {
	loads := func(stride int) []string {
		insts := make([]string, 64)
		for i := range insts {
			insts[i] = fmt.Sprintf("1 R%d LDS 1 R2 4 1 0x7efb00000000 %d 0", 4+i%8, stride)
		}

		return insts
	}

	free := simCycles(t, writeTrace(t, [][]string{loads(4)}))
	conflicted := simCycles(t, writeTrace(t, [][]string{loads(128)}))

	if free > 64*8 {
		t.Errorf("64 conflict-free shared loads took %d cycles", free)
	}

	// 64 loads x 32 wavefronts, at one wavefront per cycle.
	if conflicted < 64*32 || conflicted < 4*free {
		t.Errorf("32-way conflicted loads took %d cycles, conflict-free %d", conflicted, free)
	}
}

// smemBandwidthLoop is the loop of gpu_benchmarks' tier1 shared_mem_bandwidth
// (load, add, multiply, store back, advance) for every warp of a block of
// blockSize threads; conflict makes all 32 lanes hit one bank.
func smemBandwidthLoop(blockSize, iters int, conflict bool) [][]string {
	stride := 4
	if conflict {
		stride = 128
	}

	warps := make([][]string, blockSize/32)
	for w := range warps {
		for it := range iters {
			addr := 0x7efb00000000 + uint64((it*blockSize+w*32)%3072)*4
			warps[w] = append(warps[w],
				fmt.Sprintf("1 R5 LDS 1 R4 4 1 0x%x %d 0", addr, stride),
				"1 R6 FADD 2 R6 R5 0 0", "1 R6 FMUL 1 R6 0 0",
				fmt.Sprintf("0 STS 2 R4 R6 4 1 0x%x %d 0", addr, stride),
				"1 R4 VIADD 1 R4 0 0", "1 R8 LEA 1 R4 0 0",
				"0 ISETP.GE.AND 1 R8 0 0", "0 BRA 0 0 0", "0 YIELD 0 0 0")
		}
	}

	return warps
}

// The shared-memory model reproduces H100 PCIe shared_mem_bandwidth: cycles
// per loop iteration of one warp, for 1, 8 and 32 warps, without and with
// 32-way bank conflicts (median of the hardware runs at 1755 MHz).
func TestSharedMemoryMatchesH100SharedMemBandwidth(t *testing.T) {
	cases := []struct {
		blockSize int
		conflict  bool
		h100      float64
	}{
		{32, false, 97.7}, {256, false, 98.6}, {1024, false, 143.7},
		{32, true, 187.2}, {256, true, 509.6}, {1024, true, 2039},
	}
	for _, c := range cases {
		short := simCycles(t, writeTrace(t, smemBandwidthLoop(c.blockSize, 40, c.conflict)))
		long := simCycles(t, writeTrace(t, smemBandwidthLoop(c.blockSize, 80, c.conflict)))
		perIter := float64(long-short) / 40

		if perIter < c.h100*0.9 || perIter > c.h100*1.1 {
			t.Errorf("block %d, conflict %v: %.1f cycles per iteration, H100 %.1f",
				c.blockSize, c.conflict, perIter, c.h100)
		}
	}
}

// Spills (STL/LDL) stay in the SM: many warps storing to the same local
// address do not queue up behind each other in L2.
func TestLocalMemoryStaysOnTheSM(t *testing.T) {
	spill := make([]string, 32)
	for i := range spill {
		spill[i] = "0 STL 2 R1 R2 4 1 0x7efa15000000 4 0"
	}

	warps := make([][]string, 32)
	for i := range warps {
		warps[i] = spill
	}

	if c := simCycles(t, writeTrace(t, warps)); c > 2000 {
		t.Fatalf("32 warps x 32 spills took %d cycles", c)
	}
}

// Shared atomics to one word are applied one lane at a time, unlike loads.
func TestSharedAtomicsToOneWordSerialize(t *testing.T) {
	ops := func(op string) [][]string {
		insts := make([]string, 16)
		for i := range insts {
			insts[i] = fmt.Sprintf("1 R%d %s 1 R2 4 1 0x7efb00000000 0 0", 4+i%8, op)
		}

		return [][]string{insts}
	}

	load := simCycles(t, writeTrace(t, ops("LDS")))
	atomic := simCycles(t, writeTrace(t, ops("ATOMS.POPC.INC.32")))

	if atomic < 4*load {
		t.Fatalf("same-word atomics took %d cycles, same-word loads %d", atomic, load)
	}
}

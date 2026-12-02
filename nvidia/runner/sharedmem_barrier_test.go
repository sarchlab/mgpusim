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

#traces format = [line_num] PC mask dest_num [reg_dests] opcode src_num [reg_srcs] mem_width [adrrescompress?] [mem_addresses] immediate

#BEGIN_TB

thread block = 0,0,0

`

// writeTrace writes a one-block kernel whose warps run the given
// instruction lines (without PCs), and returns its directory.
func writeTrace(t *testing.T, warps [][]string) string {
	t.Helper()

	dir := t.TempDir()

	var b strings.Builder

	fmt.Fprintf(&b, traceHeader, 32*len(warps))

	for w, insts := range warps {
		fmt.Fprintf(&b, "warp = %d\ninsts = %d\n", w, len(insts)+1)

		for i, inst := range insts {
			fmt.Fprintf(&b, "%04x ffffffff %s\n", i*16, inst)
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
// 32-way bank conflict makes them take about 32 times the bank time.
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

	if conflicted < 16*free {
		t.Errorf("32-way conflicted loads took %d cycles, conflict-free %d", conflicted, free)
	}
}

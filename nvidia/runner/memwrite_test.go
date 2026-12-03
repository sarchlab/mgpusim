package runner_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sarchlab/mgpusim/v5/nvidia/runner"
)

// writeCopyKernel writes a copy kernel (dst[i+shift] = src[i], one float per
// thread, 256-thread blocks) over n elements as an Accel-Sim trace. With a
// shift that is not a multiple of 32 floats every warp's store covers parts
// of two cache lines, so each line is written by two warps, as in a stencil
// that writes from j = 1.
func writeCopyKernel(t *testing.T, path string, n int, shift uint64) {
	t.Helper()

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 1<<20)
	blocks := n / 256
	fmt.Fprintf(w, "-kernel name = _Z4copyPfPKf\n-kernel id = 1\n-grid dim = (%d,1,1)\n"+
		"-block dim = (256,1,1)\n-shmem = 0\n-nregs = 12\n-binary version = 90\n-cuda stream id = 0\n"+
		"-shmem base_addr = 0x00007fb139000000\n-local mem base_addr = 0x00007fb137000000\n"+
		"-nvbit version = 1.7\n-accelsim tracer version = 5\n-enable lineinfo = 0\n\n", blocks)

	for tb := range blocks {
		fmt.Fprintf(w, "#BEGIN_TB\n\nthread block = %d,0,0\n\n", tb)
		for wi := range 8 {
			off := uint64(tb*256+wi*32) * 4
			fmt.Fprintf(w, "warp = %d\ninsts = 4\n", wi)
			fmt.Fprintf(w, "0000 ffffffff 1 R4 LDG.E 1 R4 4 1 0x%x 4 0\n", triadB+off)
			fmt.Fprint(w, "0010 ffffffff 1 R9 FMUL 2 R4 R4 0 0\n")
			fmt.Fprintf(w, "0020 ffffffff 0 STG.E 2 R6 R9 4 1 0x%x 4 0\n", triadA+off+4*shift)
			fmt.Fprint(w, "0030 ffffffff 0 EXIT 0 0 0\n\n")
		}
		fmt.Fprint(w, "#END_TB\n\n")
	}

	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
}

// warmCopyCycles runs the copy kernel twice and returns the cycles of the
// second (warm cache) launch.
func warmCopyCycles(t *testing.T, n int, shift uint64) float64 {
	t.Helper()

	dir := t.TempDir()
	writeCopyKernel(t, filepath.Join(dir, "kernel-1.traceg"), n, shift)
	list := []byte("kernel-1.traceg\nkernel-1.traceg\n")
	if err := os.WriteFile(filepath.Join(dir, "kernelslist.g"), list, 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "times.json")
	if _, err := runner.Run(runner.Options{TraceDir: dir, Device: chaseDevice(), KernelTimesFile: out}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	var times []runner.KernelTime
	if err := json.Unmarshal(data, &times); err != nil || len(times) != 2 {
		t.Fatalf("kernel times: %v %s", err, data)
	}

	return float64(times[1].Cycles)
}

// Two warps writing parts of the same L2 line must not wait for each other's
// whole L2 latency: on H100 a copy whose stores are shifted by one float runs
// at about the speed of the aligned copy (it sends twice the store requests).
// With the L2 latency all inside the bank, which locks the line for it, the
// shifted copy took 17x as long.
func TestMisalignedStoresOverlapInL2(t *testing.T) {
	const n = 1 << 18
	aligned := warmCopyCycles(t, n, 0)
	shifted := warmCopyCycles(t, n, 1)
	t.Logf("copy %d floats, warm: aligned %.0f cycles, shifted by one float %.0f (%.2fx)",
		n, aligned, shifted, shifted/aligned)

	if shifted > 2.5*aligned {
		t.Errorf("shifted copy takes %.2fx the aligned one, want at most 2.5x", shifted/aligned)
	}
}

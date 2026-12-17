package runner_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sarchlab/akita/v5/sim/timing"
	"github.com/sarchlab/mgpusim/v5/nvidia/runner"
)

// Array bases of the synthetic triad (a = b + s*c), 1 GiB apart.
const (
	triadA = 0x7f1000000000
	triadB = 0x7f1040000000
	triadC = 0x7f1080000000
)

// writeTriadKernel writes gpu_benchmarks' shoc_triad kernel (one float per
// thread, 256-thread blocks) over n elements as an Accel-Sim trace, with the
// instruction sequence nvcc generates for it.
func writeTriadKernel(t *testing.T, path string, n int) {
	t.Helper()

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 1<<20)
	blocks := (n + 255) / 256
	fmt.Fprintf(w, `-kernel name = _Z12triad_kernelPfPKfS1_fi
-kernel id = 1
-grid dim = (%d,1,1)
-block dim = (256,1,1)
-shmem = 0
-nregs = 12
-binary version = 90
-cuda stream id = 0
-shmem base_addr = 0x00007fb139000000
-local mem base_addr = 0x00007fb137000000
-nvbit version = 1.7
-accelsim tracer version = 5
-enable lineinfo = 0

`, blocks)

	for tb := range blocks {
		fmt.Fprintf(w, "#BEGIN_TB\n\nthread block = %d,0,0\n\n", tb)
		for wi := range 8 {
			off := uint64(tb*256+wi*32) * 4
			fmt.Fprintf(w, "warp = %d\ninsts = 16\n", wi)
			fmt.Fprint(w, "0000 ffffffff 1 R1 MOV 0 0 0\n"+
				"0010 ffffffff 1 R6 S2R 0 0 0\n"+
				"0020 ffffffff 1 R3 S2R 0 0 0\n"+
				"0030 ffffffff 1 R6 IMAD 2 R6 R3 0 0\n"+
				"0040 ffffffff 0 ISETP.GE.AND 1 R6 0 0\n"+
				"0050 00000000 0 EXIT 0 0 0\n"+
				"0060 ffffffff 1 R7 HFMA2.MMA 2 R255 R255 0 0\n"+
				"0070 ffffffff 0 ULDC.64 0 0 0\n"+
				"0080 ffffffff 1 R4 IMAD.WIDE 2 R6 R7 0 0\n"+
				"0090 ffffffff 1 R2 IMAD.WIDE 2 R6 R7 0 0\n")
			fmt.Fprintf(w, "00a0 ffffffff 1 R4 LDG.E 1 R4 4 1 0x%x 4 0\n", triadB+off)
			fmt.Fprintf(w, "00b0 ffffffff 1 R3 LDG.E 1 R2 4 1 0x%x 4 0\n", triadC+off)
			fmt.Fprint(w, "00c0 ffffffff 1 R6 IMAD.WIDE 2 R6 R7 0 0\n"+
				"00d0 ffffffff 1 R9 FFMA 3 R3 R255 R4 0 0\n")
			fmt.Fprintf(w, "00e0 ffffffff 0 STG.E 2 R6 R9 4 1 0x%x 4 0\n", triadA+off)
			fmt.Fprint(w, "00f0 ffffffff 0 EXIT 0 0 0\n\n")
		}
		fmt.Fprint(w, "#END_TB\n\n")
	}

	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
}

// triadCycles simulates one cold triad kernel of n elements on the H100.
func triadCycles(t *testing.T, n int) float64 {
	t.Helper()

	dir := t.TempDir()
	writeTriadKernel(t, filepath.Join(dir, "kernel-1.traceg"), n)
	if err := os.WriteFile(filepath.Join(dir, "kernelslist.g"), []byte("kernel-1.traceg\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := chaseDevice()
	if v, _ := strconv.Atoi(os.Getenv("BW_DRAM_MHZ")); v > 0 {
		d.GPU.DRAMFreq = timing.Freq(v) * timing.MHz
	}

	out := filepath.Join(dir, "times.json")
	if _, err := runner.Run(runner.Options{TraceDir: dir, Device: d, KernelTimesFile: out}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	var times []runner.KernelTime
	if err := json.Unmarshal(data, &times); err != nil || len(times) != 1 {
		t.Fatalf("kernel times: %v %s", err, data)
	}

	return float64(times[0].Cycles)
}

// The memory system streams like H100 PCIe on gpu_benchmarks' shoc_triad
// (cold cache, median event time at 1755 MHz): the time the 6.3M element
// kernel adds over the 196608-element one, which leaves out the launch floor.
// The 1M-element kernel is only logged: H100 takes 40% longer for it than its
// streaming rate gives, which the simulator does not reproduce.
func TestTriadMatchesH100Bandwidth(t *testing.T) {
	if testing.Short() {
		t.Skip("simulates 7.5M threads")
	}

	const freq = 1755.0 // MHz
	hwUs := map[int]float64{196608: 31.2, 1048576: 41.1, 6291456: 83.0}
	base := triadCycles(t, 196608)

	for _, n := range []int{1048576, 6291456} {
		got := triadCycles(t, n) - base
		want := (hwUs[n] - hwUs[196608]) * freq
		bytes := float64(n-196608) * 12
		t.Logf("triad %d: +%.0f cycles (%.2f TB/s), H100 +%.0f (%.2f TB/s)",
			n, got, bytes/got*freq*1e6/1e12, want, bytes/want*freq*1e6/1e12)
		if n == 6291456 && (got < 0.9*want || got > 1.1*want) {
			t.Errorf("triad %d adds %.0f cycles, H100 %.0f (want within 10%%)", n, got, want)
		}
	}
}

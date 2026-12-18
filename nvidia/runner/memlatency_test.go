package runner_test

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sarchlab/mgpusim/v5/nvidia/platform"
	"github.com/sarchlab/mgpusim/v5/nvidia/runner"
)

// chaseBase is where the pointer-chase array starts (a typical device address).
const chaseBase = 0x7f0000000000

// chaseDevice is the H100, with CHASE_L1_KB, CHASE_L1_WAYS, CHASE_L2_LAT and
// CHASE_DRAM_LAT overriding its memory parameters for TestChaseCurveScan.
func chaseDevice() platform.Device {
	d := platform.H100()
	env := func(name string) int {
		v, _ := strconv.Atoi(os.Getenv(name))
		return v
	}

	if v := env("CHASE_L1_KB"); v > 0 {
		d.GPU.L1CacheSize = uint64(v) << 10
	}

	if v := env("CHASE_L1_WAYS"); v > 0 {
		d.GPU.L1CacheWays = v
	}

	if v := env("CHASE_L2_LAT"); v > 0 {
		d.GPU.L2BankLatency = v
	}

	if v := env("CHASE_DRAM_LAT"); v > 0 {
		d.GPU.DRAMLatency = v
	}

	if v := env("CHASE_FAR_LAT"); v > 0 {
		d.GPU.L2FarLatency = v
	}

	return d
}

// chaseKernel is one single-lane warp of gpu_benchmarks' tier1 cache_latency
// loop: each load address comes from the previous load (IMAD.WIDE then LDG),
// visiting the nodes of addrs in order.
func chaseKernel(addrs []uint64) string {
	var b strings.Builder

	fmt.Fprintf(&b, traceHeader, 32)
	fmt.Fprintf(&b, "warp = 0\ninsts = %d\n", 2*len(addrs)+1)

	pc := 0
	for _, a := range addrs {
		fmt.Fprintf(&b, "%04x 00000001 2 R2 R3 IMAD.WIDE.U32 2 R5 R6 0 0\n", pc)
		fmt.Fprintf(&b, "%04x 00000001 1 R5 LDG.E 2 R2 R3 4 0 0x%x 0\n", pc+16, a)
		pc += 32
	}

	fmt.Fprintf(&b, "%04x 00000001 0 EXIT 0 0 0\n\n#END_TB\n", pc)

	return b.String()
}

// chaseCyclesPerAccess simulates cache_latency for an array of arrayBytes
// (64-byte node spacing, random cyclic order): a primer that walks the whole
// chain when primed, then a timed chase of timed accesses from the same start.
// It returns the timed kernel's cycles per access.
func chaseCyclesPerAccess(t *testing.T, arrayBytes uint64, timed int, primed bool) float64 {
	t.Helper()

	nodes := int(arrayBytes / 64)
	perm := rand.New(rand.NewSource(42)).Perm(nodes)
	addr := func(i int) uint64 { return chaseBase + uint64(perm[i%nodes])*64 }

	primer := []uint64{addr(0)}
	if primed {
		primer = primer[:0]
		for i := 0; i < nodes; i++ {
			primer = append(primer, addr(i))
		}
	}

	chase := make([]uint64, timed)
	for i := range chase {
		chase[i] = addr(i)
	}

	dir := t.TempDir()
	files := map[string]string{
		"kernel-1.traceg": chaseKernel(primer),
		"kernel-2.traceg": chaseKernel(chase),
		"kernelslist.g":   "kernel-1.traceg\nkernel-2.traceg\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(dir, "times.json")
	if _, err := runner.Run(runner.Options{
		TraceDir: dir, Device: chaseDevice(), KernelTimesFile: out,
	}); err != nil {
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

	return float64(times[1].Cycles) / float64(timed)
}

// chaseSteadyCycles is the steady-state cycles per access: the extra time of
// a timed chase twice as long, per extra access. It leaves out what the hardware
// spreads over its 131072 timed accesses (launch, the first lap that fills a
// cold L1).
func chaseSteadyCycles(t *testing.T, arrayBytes uint64, timed int, primed bool) float64 {
	t.Helper()

	one := chaseCyclesPerAccess(t, arrayBytes, timed, primed) * float64(timed)
	two := chaseCyclesPerAccess(t, arrayBytes, 2*timed, primed) * float64(2*timed)

	return (two - one) / float64(timed)
}

// The memory hierarchy reproduces H100 PCIe cache_latency: steady-state cycles
// per dependent access (median hardware time at 1755 MHz, 131072 accesses) in
// L1, where L1 runs out, in L2 and from DRAM.
func TestChaseMatchesH100CacheLatency(t *testing.T) {
	cases := []struct {
		name   string
		bytes  uint64
		primed bool
		hw     float64
	}{
		{"16KiB-L1", 16 << 10, true, 39.5},
		{"192KiB-L1", 192 << 10, true, 44.4},
		{"224KiB-L1-edge", 224 << 10, true, 77.7},
		{"2MiB-L2", 2 << 20, true, 268.7},
		{"256MiB-DRAM", 256 << 20, false, 658.3},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := chaseSteadyCycles(t, c.bytes, 4096, c.primed)
			if got < 0.9*c.hw || got > 1.1*c.hw {
				t.Errorf("%.1f cycles per access, H100 %.1f (want within 10%%)", got, c.hw)
			}
		})
	}
}

// TestChaseCurveScan prints the simulated pointer-chase curve (CHASE_SCAN=1).
func TestChaseCurveScan(t *testing.T) {
	if os.Getenv("CHASE_SCAN") == "" {
		t.Skip("set CHASE_SCAN=1")
	}

	for _, kb := range []uint64{16, 32, 64, 128, 192, 208, 224, 256, 512, 2048} {
		c := chaseSteadyCycles(t, kb<<10, 4096, true)
		t.Logf("%6d KiB primed: %6.1f cycles = %6.1f ns", kb, c, c/1.755)
	}

	if os.Getenv("CHASE_SCAN_FAR") != "" { // the far-L2 band: slow, the primer walks the whole array
		for _, mb := range []uint64{24, 32, 40, 48} {
			c := chaseSteadyCycles(t, mb<<20, 4096, true)
			t.Logf("%6d MiB primed: %6.1f cycles = %6.1f ns", mb, c, c/1.755)
		}
	}

	c := chaseSteadyCycles(t, 256<<20, 4096, false)
	t.Logf("256 MiB cold: %6.1f cycles = %6.1f ns", c, c/1.755)
}

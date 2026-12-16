package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"

	"github.com/fatih/color"
)

var benchmarkFilter = flag.String("benchmark", "",
	`Regular expression for the benchmarks to run. Leaving it empty will run 
all the benchmarks.`)
var numGPU = flag.Int("num-gpu", 0,
	`Only run the benchmark cases with certain number of GPUs.`)
var onlyParallel = flag.Bool("only-parallel", false,
	`Only run the parallel benchmark cases.`)
var noParallel = flag.Bool("no-parallel", false,
	`Skip the parallel benchmark cases.`)
var onlyUnifiedMemory = flag.Bool("only-unified-memory", false,
	`Only run the unified memory benchmark cases.`)
var noUnifiedMemory = flag.Bool("no-unified-memory", false,
	`Skip the unified memory benchmark cases.`)
var onlyUnifiedGPU = flag.Bool("only-unified-gpu", false,
	`Only run the unified GPU benchmark cases.`)
var noUnifiedGPU = flag.Bool("no-unified-gpu", false,
	`Skip the unified GPU benchmark cases.`)
var onlyTiming = flag.Bool("only-timing", false,
	`Only run the timing benchmark cases.`)
var noTiming = flag.Bool("no-timing", false,
	`Skip the timing benchmark cases.`)
var onlyPageMigration = flag.Bool("only-page-migration", false,
	`Only run the page migration benchmark cases.`)
var noPageMigration = flag.Bool("no-page-migration", false,
	`Skip the page migration benchmark cases.`)
var archFilter = flag.String("arch", "",
	`Only run benchmarks for specified architecture (gcn3 or cdna3). Empty means all.`)

type benchmark struct {
	benchmarkPath  string
	executablePath string
	executable     string
	sizeArgs       []string
	cases          []benchmarkCase
}

type benchmarkCase struct {
	gpus          []int
	timing        bool
	unifiedGPU    bool
	unifiedMemory bool
	parallel      bool
	arch          string // GPU architecture: "gcn3" (when empty) or "cdna3"
	gpuType       string // GPU model: "r9nano" or "mi300x"; empty follows arch

	// pageMigration marks the cases that are selected to exercise page
	// migration between GPUs. Every timing case with unified memory on
	// several GPUs migrates pages, on faults, by default; these are the ones
	// that -only-page-migration runs.
	pageMigration bool
}

func (b benchmark) compile() error {
	goExecutable, err := exec.LookPath("go")
	if err != nil {
		return err
	}

	cmd := &exec.Cmd{
		Path:   goExecutable,
		Dir:    b.executablePath,
		Args:   []string{"go", "build"},
		Stdout: os.Stdout,
		Stdin:  os.Stdin,
	}

	fmt.Print(cmd.String())

	if err := cmd.Run(); err != nil {
		color.Red("\tFailed")
		return err
	}

	color.Green("\tSucceed")
	return nil
}

func (b benchmark) runCase(c benchmarkCase) error {
	stdout, err := os.Create(b.executablePath + "/stdout.debug")
	if err != nil {
		return err
	}
	defer stdout.Close()

	stderr, err := os.Create(b.executablePath + "/stderr.debug")
	if err != nil {
		return err
	}
	defer stdout.Close()

	args := b.populateArgs(c)

	cmd := &exec.Cmd{
		Path:   b.executable,
		Dir:    b.executablePath,
		Args:   args,
		Stdout: stdout,
		Stderr: stderr,
	}

	fmt.Print(cmd.String())

	if execErr := cmd.Run(); execErr != nil {
		color.Red("\tFailed\n")

		fmt.Printf("\nError: %v\n", execErr)

		return execErr
	}

	// stdout content must be empty
	stdout.Seek(0, io.SeekStart)
	stdoutContent, err := io.ReadAll(stdout)
	if err != nil {
		return err
	}

	if len(stdoutContent) != 0 {
		color.Red("\tFailed, stdout is not empty\n")
		return fmt.Errorf("stdout is not empty")
	}

	color.Green("\tSucceed\n")
	return nil
}

func (b benchmark) populateArgs(c benchmarkCase) []string {
	args := append(
		[]string{b.executable, "-verify", "--report-all"},
		b.sizeArgs...,
	)

	gpuArg := b.populateGPUArgs(c)
	args = append(args, gpuArg)

	if c.timing {
		args = append(args, "-timing=true")
	} else {
		args = append(args, "-timing=false")
	}

	if c.parallel {
		args = append(args, "-parallel=true")
	} else {
		args = append(args, "-parallel=false")
	}

	if c.unifiedMemory {
		args = append(args, "-use-unified-memory=true")
	} else {
		args = append(args, "-use-unified-memory=false")
	}

	arch, gpuType := c.target()
	args = append(args, "-arch="+arch, "-gpu="+gpuType)

	return args
}

// target names the architecture and the GPU model of a case. The samples run
// CDNA3 on MI300X when they are given neither, so a case always passes both: a
// case without an architecture is a GCN3 case, and a case without a GPU model
// runs on the model of its architecture.
func (c benchmarkCase) target() (arch, gpuType string) {
	arch, gpuType = c.arch, c.gpuType
	if arch == "" {
		arch = "gcn3"
	}

	if gpuType == "" {
		gpuType = "r9nano"
		if arch == "cdna3" {
			gpuType = "mi300x"
		}
	}

	return arch, gpuType
}

func (b benchmark) populateGPUArgs(c benchmarkCase) string {
	gpuArg := ""
	if c.unifiedGPU {
		gpuArg = "-unified-gpus="
	} else {
		gpuArg = "-gpus="
	}

	for i, g := range c.gpus {
		if i != 0 {
			gpuArg += ","
		}
		gpuArg += fmt.Sprint(g)
	}

	return gpuArg
}

func shouldRunBenchmark(b benchmark) bool {
	if *benchmarkFilter == "" {
		return true
	}

	re := regexp.MustCompile(*benchmarkFilter)

	return re.MatchString(b.executable)
}

//nolint:gocyclo
func shouldRunBenchmarkCase(b benchmark, c benchmarkCase) bool {
	if *numGPU != 0 && len(c.gpus) != *numGPU {
		return false
	}

	if *onlyParallel && !c.parallel {
		return false
	}

	if *noParallel && c.parallel {
		return false
	}

	if *onlyUnifiedGPU && !c.unifiedGPU {
		return false
	}

	if *noUnifiedGPU && c.unifiedGPU {
		return false
	}

	if *onlyUnifiedMemory && !c.unifiedMemory {
		return false
	}

	if *noUnifiedMemory && c.unifiedMemory {
		return false
	}

	if *onlyTiming && !c.timing {
		return false
	}

	if *noTiming && c.timing {
		return false
	}

	if *onlyPageMigration && !c.pageMigration {
		return false
	}

	if *noPageMigration && c.pageMigration {
		return false
	}

	// Filter by architecture
	if *archFilter != "" {
		if caseArch, _ := c.target(); caseArch != *archFilter {
			return false
		}
	}

	return true
}

func run() {
	failed := false

	for _, b := range benchmarks {
		if !shouldRunBenchmark(b) {
			continue
		}

		err := b.compile()
		if err != nil {
			fmt.Println(err)
			failed = true
			continue
		}

		for _, c := range b.cases {
			if !shouldRunBenchmarkCase(b, c) {
				continue
			}

			err := b.runCase(c)
			if err != nil {
				fmt.Println(err)
				failed = true
			}
		}
	}

	if failed {
		os.Exit(2)
	}
}

func main() {
	flag.Parse()
	run()
}

// Command instruction_sequence runs a gfx942 producer/consumer pair or
// delegates a legacy loop_control or loop_layout case to loop_wait.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/microbench/loopkernels"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

var (
	pattern = flag.String("pattern", "dependency_chain", "dependency_chain, loop_control or loop_layout.")
	pair    = flag.String("instruction-pair", "valu_valu",
		"valu_valu, valu_salu, valu_branch, salu_valu, salu_branch, valu_vmem, valu_lds or firstlane.")
	dependency = flag.String("dependency", "dependent", "dependent or independent.")
	gap        = flag.Int("instruction-gap", 0,
		"Independent instructions between producer and consumer (0,1,2,3,4,8,16,64).")
	waves       = flag.Int("num-waves", 1, "Full waves in the workgroup (1,4,16).")
	iterations  = flag.Int("iterations", 4096, "Iterations per lane (legacy default 65536).")
	blocks      = flag.Int("num-blocks", 1, "Workgroups, fixed to one for dependency_chain.")
	layout      = flag.String("layout", "head_offset_8", "Legacy loop layout, default entry_offset_0 for loop_layout.")
	instruction = flag.String("instruction", "v_fma_f32", "Legacy instruction, default v_add_u32 for loop_layout.")
	ops         = flag.Int("ops-per-iter", 4, "Legacy body length, default 2 for loop_layout.")
	threads     = flag.Int("threads-per-block", 64, "Legacy workgroup size.")
)

func parse() error {
	given := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if *pattern == "dependency_chain" {
		if *waves != 1 && *waves != 4 && *waves != 16 {
			return fmt.Errorf("unsupported num-waves %d", *waves)
		}
		if given["threads-per-block"] && *threads != *waves*64 {
			return fmt.Errorf("threads-per-block must equal 64 times num-waves")
		}
		*threads = *waves * 64
		_, err := loopkernels.InstructionSequenceKernel(*pair, *dependency, *gap, *iterations, *blocks, *threads)
		return err
	}
	if *pattern != "loop_control" && *pattern != "loop_layout" {
		return fmt.Errorf("unknown pattern %q", *pattern)
	}
	if !given["iterations"] {
		*iterations = 65536
	}
	if *pattern == "loop_layout" {
		if !given["layout"] {
			*layout = "entry_offset_0"
		}
		if !given["instruction"] {
			*instruction = "v_add_u32"
		}
		if !given["ops-per-iter"] {
			*ops = 2
		}
	}
	if (*pattern == "loop_layout") != strings.HasPrefix(*layout, "entry_offset_") {
		return fmt.Errorf("layout does not match pattern")
	}
	if err := loopkernels.CheckLaunch(*iterations, *blocks, *threads); err != nil {
		return err
	}
	_, err := loopkernels.LoopWaitKernel(*layout, *instruction, *ops, *iterations)
	return err
}

func main() {
	flag.Parse()
	if err := parse(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	config := sample.ParseConfig()
	simulation, runtime, finish := config.Build()
	runner := runner.New(simulation, runtime)
	var benchmark *loopkernels.Benchmark
	if *pattern == "dependency_chain" {
		benchmark = loopkernels.NewInstructionSequence(runtime)
		benchmark.Instruction = *pair
		benchmark.Dependency = *dependency
		benchmark.InstructionGap = *gap
	} else {
		benchmark = loopkernels.NewLoopWait(runtime)
		benchmark.Layout = *layout
		benchmark.Instruction = *instruction
		benchmark.OpsPerIter = *ops
	}
	benchmark.Iterations = *iterations
	benchmark.NumBlocks = *blocks
	benchmark.ThreadsPerBlock = *threads
	benchmark.Arch = config.ArchType
	config.Configure(benchmark)
	runner.AddBenchmark(benchmark)
	if err := simulation.Initialize(); err != nil {
		panic(err)
	}
	if err := runner.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}

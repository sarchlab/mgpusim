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
		fmt.Sprintf("Supported pairs: %v.", loopkernels.InstructionSequencePairs()))
	dependency = flag.String("dependency", "dependent", "dependent or independent.")
	gap        = flag.Int("instruction-gap", 0,
		fmt.Sprintf("Independent instructions between producer and consumer: %v.", loopkernels.InstructionSequenceGaps()))
	waves       = flag.Int("num-waves", 1, "Full waves in the workgroup (1,4,16).")
	iterations  = flag.Int("iterations", 4096, "Iterations per lane (legacy default 65536).")
	blocks      = flag.Int("num-blocks", 1, "Workgroups, fixed to one for dependency_chain.")
	layout      = flag.String("layout", "head_offset_8", "Legacy loop layout, default entry_offset_0 for loop_layout.")
	instruction = flag.String("instruction", "v_fma_f32", "Legacy instruction, default v_add_u32 for loop_layout.")
	ops         = flag.Int("ops-per-iter", 4, "Legacy body length, default 2 for loop_layout.")
	threads     = flag.Int("threads-per-block", 64, "Legacy workgroup size.")
)

// Keep both aliases for parity with GPU Benchmarks. The release schedule
// still runs these cases once through loop_wait.
type legacyOptions struct {
	layout, instruction string
	ops, iterations     int
}

func (o *legacyOptions) resolve(name string, given map[string]bool) error {
	if name != "loop_control" && name != "loop_layout" {
		return fmt.Errorf("unknown pattern %q", name)
	}
	for _, key := range []string{"instruction-pair", "dependency", "instruction-gap", "num-waves"} {
		if given[key] {
			return fmt.Errorf("-%s only applies to dependency_chain", key)
		}
	}
	if !given["iterations"] {
		o.iterations = 65536
	}
	if name == "loop_layout" {
		if !given["layout"] {
			o.layout = "entry_offset_0"
		}
		if !given["instruction"] {
			o.instruction = "v_add_u32"
		}
		if !given["ops-per-iter"] {
			o.ops = 2
		}
	}
	if (name == "loop_layout") != strings.HasPrefix(o.layout, "entry_offset_") {
		return fmt.Errorf("layout does not match pattern")
	}
	return nil
}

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
	o := legacyOptions{*layout, *instruction, *ops, *iterations}
	if err := o.resolve(*pattern, given); err != nil {
		return err
	}
	*layout, *instruction, *ops, *iterations = o.layout, o.instruction, o.ops, o.iterations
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

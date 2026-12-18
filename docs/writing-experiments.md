# Writing experiments

An experiment is a small `main` package that builds a platform, adds one or
more benchmarks and runs them. The samples in
[amd/samples](../amd/samples) are the reference. Copy the one closest to your
workload and change it.

## A minimal experiment

Create a Go module and write a `main.go` like the FIR sample in
[amd/samples/fir/fir.go](../amd/samples/fir/fir.go).

```sh
go mod init example.com/myexperiment
```

```go
package main

import (
	"flag"

	"github.com/sarchlab/mgpusim/v5/amd/benchmarks/heteromark/fir"
	"github.com/sarchlab/mgpusim/v5/amd/samples/runner"
	"github.com/sarchlab/mgpusim/v5/amd/samples/sample"
)

func main() {
	flag.Parse()

	config := sample.ParseConfig()
	simulation, runtime, finish := config.Build()
	r := runner.New(simulation, runtime)

	benchmark := fir.NewBenchmark(runtime)
	benchmark.Length = 4096
	benchmark.Arch = config.ArchType

	config.Configure(benchmark)
	r.AddBenchmark(benchmark)

	if err := simulation.Initialize(); err != nil {
		panic(err)
	}
	if err := r.Run(); err != nil {
		panic(err)
	}
	if err := finish(); err != nil {
		panic(err)
	}
}
```

Then fetch the dependencies and run it.

```sh
go mod tidy
go run . -timing -verify -gpu=mi300x -arch=cdna3 -disable-rtm -metric-file-name=fir
```

The command names the device and the ISA so that it also works with the
released v5.7.2, where the samples default to the R9 Nano. The MI300X default
exists only in this checkout so far.

`sample.ParseConfig()` reads the shared flags. `config.Build()` creates the
emulation or timing platform. `config.Configure` applies the GPU selection,
unified memory and verification choices to the benchmark. `finish()` flushes
the metrics and ends the simulation.
[Runtime and benchmark steps](runtime-and-benchmark-steps.md) explains how a
benchmark submits work in rounds.

## Shared flags

Every program that calls `sample.ParseConfig()` accepts these flags. Run it
with `-h` for the full list.

| Flag | Effect |
| --- | --- |
| `-timing` | Run timing simulation. Without it the program runs functional emulation. |
| `-verify` | Compare the GPU output with a CPU reference. |
| `-gpu=<model>` | Timing platform. One of `mi300x`, `mi355x`, `waferscale` or `r9nano` (deprecated). |
| `-arch=<isa>` | ISA. One of `cdna3`, `cdna4` or `gcn3`. `gfx942` and `gfx950` are accepted aliases. |
| `-gpus=1,2` | GPUs that the benchmark uses. Ranges such as `1-4` work. |
| `-unified-gpus=1-4` | Present several GPUs to the benchmark as one device. |
| `-use-unified-memory` | Share memory between GPUs with [page migration](page-migration.md). |
| `-parallel` | Use the parallel simulation engine. |
| `-report-all` | Record instruction, cache, TLB, RDMA and DRAM statistics. |
| `-metric-file-name=<name>` | Write `<name>.sqlite3`. The default name is `akita_sim_<id>.sqlite3`. |
| `-disable-rtm` | Do not start the AkitaRTM monitoring portal. |
| `-max-inst=<n>` | Stop after `n` retired instructions. |
| `-debug-isa` | Write an ISA debugging file in emulation. |
| `-trace-vis` | Record visualization traces. |

## Selecting the device

`-arch` selects the ISA. For a benchmark with several kernel images it also
selects a compatible binary where one is available. `-gpu` selects the timing
platform.

| Flags given | ISA | GPU model |
| --- | --- | --- |
| neither | CDNA3 | `mi300x` |
| `-gpu=mi300x` | CDNA3 | `mi300x` |
| `-gpu=mi355x` | CDNA4 | `mi355x` |
| `-gpu=r9nano` or `-gpu=waferscale` | GCN3 | as given |
| `-arch=cdna3` | CDNA3 | `mi300x` |
| `-arch=cdna4` | CDNA4 | `mi355x` |
| `-arch=gcn3` | GCN3 | `r9nano` |
| both | as given | as given |

An explicit pair is used exactly as given and the two flags are not checked
against each other. Some legacy samples embed one fixed kernel image and
ignore `-arch`. Run them on the device that matches their kernel. Timing runs
on the R9 Nano print a deprecation warning.

## Reading the results

Timing runs write a SQLite file. The `mgpusim_metrics` table has the columns
`Location`, `What`, `Value` and `Unit`. Kernel time is always recorded.

```sh
sqlite3 -header -column fir.sqlite3 \
  "SELECT Location, What, Value, Unit FROM mgpusim_metrics ORDER BY Location;"
```

The `Driver` row of `kernel_time` is the kernel busy time across all GPUs.
Each `GPU[n].CommandProcessor` row is the kernel busy time of one GPU.
Functional emulation writes no timing metrics.

## Changing the hardware

To change platform parameters, build the platform yourself with
`timingconfig.MakeBuilder()` from
[amd/samples/runner/timingconfig](../amd/samples/runner/timingconfig) and pass
the runtime it returns to `runner.New`. To change a component or a device
model, work in a fork of MGPUSim and point your module at it.

```sh
go mod edit -replace github.com/sarchlab/mgpusim/v5=../mgpusim
```

To use a local Akita checkout, run the next command in the module you build.
For a standalone experiment, use the experiment's directory. For a bundled
sample, use the MGPUSim repository root. Go ignores replacement directives in
dependency modules. Adjust the relative path to point to your checkout and
keep this change local.

```sh
go mod edit -replace github.com/sarchlab/akita/v5=../akita
```

New components must follow the
[Akita v5 architecture rules](https://github.com/sarchlab/akita/blob/main/doc/architecture.md).

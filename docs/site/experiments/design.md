---
title: Design an experiment
description: Change the workgroup size on AMD or hold an NVIDIA trace fixed while testing a hardware change.
---

Choose a [device](../../getting-started/choosing/), predict a measurable effect and decide which inputs to hold fixed. Save the simulator commit, command and output for each run. Use a fresh output name to keep earlier results.

## Compare two workgroup sizes

Can smaller workgroups shorten a finite impulse response (FIR) filter on MI300X? From the repository root, build once. Keep the default 4,096 input samples and 16 taps.

```sh
go build ./amd/samples/fir
for n in 64 256; do
  ./fir -timing -verify \
    -block-size="$n" -metric-file-name="fir-$n"
  sqlite3 -readonly -header -column "fir-$n.sqlite3" "
    SELECT $n AS threads, round(Value * 1e6, 3) AS time_us
    FROM mgpusim_metrics
    WHERE What = 'kernel_time' AND Location = 'GPU[1].CommandProcessor';"
done
```

Check for **`Passed!`** in both runs. Compare the [command processor times](../results/#read-the-timing-results) in microseconds.

| Threads per workgroup | Workgroups | Wavefronts per workgroup |
| ---: | ---: | ---: |
| 64 | 64 | 1 |
| 256 | 16 | 4 |

Both runs issue 64 wavefronts. Smaller groups let the scheduler distribute work across more compute units. They also repeat the [kernel's coefficient loads](https://github.com/sarchlab/mgpusim/blob/main/amd/benchmarks/heteromark/fir/native/fir.cpp) more often because each group loads its own copy. Check [a trace](../daisen/) before attributing a timing change to placement.

## Write a host program

Start with the [FIR host](https://github.com/sarchlab/mgpusim/blob/main/amd/samples/fir/fir.go). It builds the platform, configures the benchmark and runs it. The benchmark owns inputs, dispatches and verification. Change the platform builder for a hardware experiment.

Read [Runtime and benchmark steps](https://github.com/sarchlab/mgpusim/blob/main/docs/runtime-and-benchmark-steps.md) before changing host buffer lifetimes. For a new CDNA3 kernel, follow the [gfx942 build guide](https://github.com/sarchlab/mgpusim/blob/main/docs/gfx942-kernel-build.md).

## Control an NVIDIA replay

For a hardware change, replay the same [SASS trace](../../nvidia/traces/) with both models. Match launches by index in the [timing output](../results/#nvidia-replay-results). If your change alters the executed instructions or memory addresses, [collect a fresh trace](../../nvidia/collection/).

Try [changing the NVIDIA launch delay in Go](../../nvidia/configuration/). For a complete AMD experiment, [change how a Unified GPU schedules workgroups](../workgroup-scheduling/) and measure remote traffic.

---
title: Application suites
description: Run the two kernels of PolyBench ATAX on MI300X or collect and replay a matching problem size on H100.
---

Tier 2 benchmarks let you test whether an effect seen in a [microbenchmark](../microbenchmarks/) matters to an application. PolyBench ATAX computes **y = Aᵀ(Ax)** in two launches. The first reads rows of A to form a temporary vector. The second reads columns of A and consumes that vector.

## Run ATAX on MI300X

Use a 256 × 256 matrix for a small first run. The [Go sample](https://github.com/sarchlab/mgpusim/tree/main/amd/samples/atax) includes both kernels.

```sh
go run ./amd/samples/atax -gpu=mi300x -x=256 -y=256 \
  -timing -verify -report-kernel-dispatches -metric-file-name=atax
sqlite3 -readonly -header -column atax.sqlite3 "
  SELECT Kernel, (EndPS - StartPS) / 1e6 AS time_us
  FROM mgpusim_kernel_dispatches ORDER BY StartPS;"
```

## Replay ATAX on H100

Follow [trace collection](../../nvidia/collection/) to record the [CUDA host](https://github.com/sarchlab/mgpusim/tree/main/nvidia/benchmarks/polybench/atax) with `-x 256 -y 256` on an H100. Once you have that trace, you can replay it without a GPU.

```sh
go run ./nvidia -trace-dir nvidia/traces/atax-256 -kernel-times atax-times.json
```

Compare the fraction of time spent in each kernel. The JSON gives cycles per launch. The two hosts initialize A and x differently. Matching dimensions fixes the mathematical problem size, but the generated instructions can differ.

## Choose another application

Browse the [AMD samples](https://github.com/sarchlab/mgpusim/tree/main/amd/samples) for HeteroMark FIR, SHOC FFT or Rodinia HotSpot. The [bundled CUDA programs](https://github.com/sarchlab/mgpusim/tree/main/nvidia/benchmarks) cover PolyBench and Rodinia. [GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier2) also includes graph workloads such as PageRank and shortest paths.

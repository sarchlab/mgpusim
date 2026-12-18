---
title: Replay an NVIDIA trace
description: Replay the bundled Vector Add trace on an H100 model and inspect the simulated cycles of one launch.
---

The repository includes a [Vector Add trace](https://github.com/sarchlab/mgpusim/tree/main/nvidia/trace/testdata/vectoradd). Each thread adds a pair of numbers. The trace records the instructions that the GPU executed, including the addresses it accessed.

## Run the example

From the repository root after [installation](../installation/), run the H100 timing model.

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd
```

Look for **1 kernel** and **16 warps**. The file contains two thread blocks with 256 threads each. Each warp has 32 threads, so two blocks give 2 × 256 ÷ 32 = 16 warps. The original grid in the header was larger. The reported time covers the excerpt.

## Inspect one launch

Save the per-kernel timing and the instruction mix to separate files.

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd \
  -kernel-times times.json -opcode-mix mix.json
cat times.json
```

In the first record, subtract `start_cycle` from `end_cycle`. This gives `cycles` for the launch. The driver can spend time before the kernel starts, so the terminal’s total simulated cycles may be larger.

Open `mix.json` and find the load and store instructions. Each count describes warp instructions. One instruction can touch several [cache lines](../../nvidia/memory/).

## Try a different configuration

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd -device A100
```

Check that the warp count stays fixed. The device changes how the simulator times the same work. This exercise does not measure an A100 running a newly compiled program. The A100 preset is experimental.

[Understand the results](../../experiments/results/#nvidia-replay-results) · [Collect a CUDA trace](../../nvidia/collection/) · [Explore the NVIDIA model](../../nvidia/overview/)

---
title: Choose a workload
description: Choose a workload for a GPU experiment, from an isolated memory access to a language model forward pass.
---

Start with the smallest workload that exercises the behavior you want to change. For example, use a pointer chase to study a cache, then run a matrix or graph kernel to see whether the change helps an application.

- **[AMD](../../getting-started/amd/)** runs compiled GPU kernels. A Go sample prepares the inputs and launches the kernels. Some samples embed the binaries. Others need a separate download.
- **[NVIDIA](../../getting-started/nvidia/)** replays SASS traces. Reuse a trace to compare hardware models on the same instruction stream. [Collect a new trace](../../nvidia/collection/) if the program takes a different path or accesses different addresses.

## Microbenchmarks

[Tier 1](../microbenchmarks/) isolates one effect at a time. Vary the size of a pointer chain to study memory latency, or change the number of concurrent requests to study bandwidth.

## Application suites

[Tier 2](../suites/) includes PolyBench, Rodinia and other suites. Start with ATAX to see how two kernels use the same matrix in different orders.

## Libraries

[Tier 3](../libraries/) runs the kernels behind library calls. Compare convolution algorithms and measure how much time goes into rearranging tensors.

## Languages

[Tier 4](../languages/) covers Triton on both platforms and FlyDSL and TLX on AMD. Choose an operation and hold its dimensions and precision fixed to compare generated kernels.

## Inference

[Tier 5](../inference/) covers prompt processing and token generation. The AMD examples run both stages. The NVIDIA examples focus on prompt processing.

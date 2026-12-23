---
title: What can I run?
description: Explore application benchmarks, GPU libraries, kernels written in GPU languages, and language model inference.
---

Try the [AMD samples](https://github.com/sarchlab/mgpusim/tree/main/amd/samples) for ready-to-run kernels. For NVIDIA, start with the [bundled Vector Add trace](../nvidia/) or [record a trace](../../nvidia/collection/) of a CUDA program from [GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks).

## Applications

| Workload | Examples | What to explore |
| --- | --- | --- |
| Linear algebra | PolyBench ATAX, BiCG | How row and column access affect cache reuse |
| Scientific computing | Rodinia HotSpot, SHOC Stencil2D | How neighboring threads share data |
| Graph processing | BFS, PageRank | How uneven work affects GPU utilization |
| Signal processing | HeteroMark FIR, SHOC FFT | How performance scales with input size |

**Try ATAX.** One kernel reads a matrix by row, the next by column. Run both on the default MI300X with the same 256 × 256 matrix.

```sh wrap
go run ./amd/samples/atax -x=256 -y=256 -timing -verify -report-kernel-dispatches -metric-file-name=atax
```

Open `atax.sqlite3` in a [SQLite viewer](../../experiments/results/#browse-the-database). In `mgpusim_kernel_dispatches`, compare `EndPS - StartPS` for the two launches. Which one took longer?

## GPU libraries

- **Matrix multiplication** · [hipBLASLt](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/hipblaslt), [rocBLAS](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/rocblas) and cuBLAS
- **Convolution** · [MIOpen](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/miopen#run) and cuDNN
- **FFT and sparse operations** · rocFFT, cuFFT, rocSPARSE and cuSPARSE

A library call can launch several kernels. Compare MIOpen’s direct and implicit GEMM convolutions to see how much time goes into rearranging tensors. The MI300X samples use downloadable kernel bundles. [CUDA library examples](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier3) provide programs to trace.

## GPU languages

Explore **Triton** on AMD and NVIDIA, plus **FlyDSL** and **TLX** on AMD. The [MI300X catalog](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier4#run-a-case) includes two implementations of the same FP16 vector addition. Compare case 0 (Triton) with case 64 (FlyDSL) to see how generated code affects runtime.

## LLM inference

- **MI300X** · Run [TinyStories or SmolLM2](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier5#local-execution) with prepared weights and prompts. Start with TinyStories 260K and two tokens to compare prompt processing with one decode step.
- **H100** · Record a prefill trace from a miniature Transformers model such as [Llama](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier5/llama_inference). Vary prompt length to study the cost of producing the first token.

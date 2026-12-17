---
title: Workloads
description: Choose a benchmark from five tiers of AMD workloads.
---

MGPUSim runs GPU code objects. A Go host prepares inputs and launches the kernels. The examples below use specific compiled workloads. Running an arbitrary Python or HIP application requires preparing the kernel binaries and host logic.

## Languages

The [Tier 4 catalog](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier4) includes 1,834 Triton, 618 FlyDSL and 240 TLX configurations across 13 operations in total. Follow the catalog instructions to download and verify its gfx942 bundle and set `TIER4_CATALOG`.

```sh
go run ./amd/samples/tier4 -case=0 -gpu=mi300x -arch=cdna3 -timing -verify -disable-rtm
```

Case 0 is an FP16 Triton vector addition over 1,024 elements. The Go host reproduces the recorded launch geometry and binds device pointers to the simulated allocations.

## Libraries

Tier 3 includes compiled kernels from [hipBLASLt](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/hipblaslt), [rocBLAS](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/rocblas), [MIOpen](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/miopen) and [AITER](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/aiter). Each guide specifies the required binary bundle and supported cases.

## Inference

Tier 5 models TinyStories and SmolLM2 inference. Prefill produces the first token. Decode feeds each token back and extends the same KV cache. The kernels perform attention, sampling and activation computations.

| Model | Sizes | Batch sizes |
| --- | --- | --- |
| TinyStories | 260K, 15M, 42M, 110M | 1, 4, 16, 64 |
| SmolLM2 | 135M, 360M | 1, 4, 16, 64 |

The [inference guide](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier5) covers weights, prompts and FP16, BF16 and FP8 cases. Large timing runs can take hours. Start with the smallest case.

## Applications and microbenchmarks

Use [Tier 1 microbenchmarks](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/microbench) to isolate instruction or memory behavior. Tier 2 includes HIP applications from suites such as Rodinia, PolyBench and SHOC. Browse [the sample programs](https://github.com/sarchlab/mgpusim/tree/main/amd/samples) for runnable entry points.

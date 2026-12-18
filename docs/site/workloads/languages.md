---
title: GPU programming languages
description: Compare compiled Triton and FlyDSL kernels on MI300X and find a comparable Triton trace input for H100.
---

A language such as Triton can generate different instructions for the same operation on different GPUs. MGPUSim executes the compiled AMD kernels or replays the instructions recorded on NVIDIA. Both workflows compile the kernel before simulation.

## Compare Triton and FlyDSL on MI300X

The [Tier 4 catalog](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier4) covers 13 operations across 1,834 Triton, 618 FlyDSL and 240 TLX configurations. Follow the [catalog setup](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier4#run-a-case) to download and verify the gfx942 bundle. Set `TIER4_CATALOG` to the directory containing `catalog/` and `images/`.

From the MGPUSim root, run two implementations of a 1,024-element FP16 vector addition. Cases **0** (Triton) and **64** (FlyDSL) both specify 256 elements per block and two warps.

```sh
for id in 0 64; do
  go run ./amd/samples/tier4 -case="$id" -gpu=mi300x \
    -timing -verify -disable-rtm -metric-file-name="add-$id"
done
```

Compare [kernel time](../../experiments/results/) in `add-0.sqlite3` and `add-64.sqlite3`. For another operation, inspect `amd/benchmarks/tier4/cases.jsonl.gz`. For example, `pipeline_gemm` includes both Triton and TLX implementations. Some cases launch several kernels.

## Match a Triton input on H100

The smallest [selected CUDA vector addition](https://github.com/sarchlab/gpu_benchmarks/blob/main/tier4/triton_vector_add/params_selected.json) also has 1,024 elements, but uses FP32, a block size of 1,024 and four warps. **AMD case 176** matches those settings.

Set `BENCH_PARAM_n=1024` when [collecting a trace](../../nvidia/collection/) of the [Triton program](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier4/triton_vector_add). Inspect the `vector_add_kernel` launch and account for the different hardware widths. Each H100 warp has 32 lanes and each MI300X wavefront has 64.

---
title: GPU libraries
description: Compare two MIOpen convolution algorithms and identify all the launches that belong to a library call.
---

**How many kernels does one library call launch?** A convolution can include several kernels that rearrange the data. Tier 3 lets you measure those costs alongside the arithmetic.

## Compare two MIOpen solvers

Follow the [MIOpen setup](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/miopen#run) to download and verify the gfx942 archive. Set `MIOPEN_CATALOG` to the extracted directory. From the MGPUSim root, run both solvers on the same 8 × 8 input with a 3 × 3 filter.

```sh
for solver in direct implicit_gemm; do
  go run ./amd/samples/miopen -gpu=mi300x -operation=conv2d \
    -size=8 -kernel-size=3 -solver="$solver" -timing -verify \
    -report-kernel-dispatches -metric-file-name="conv-$solver"
done
```

Open `mgpusim_kernel_dispatches` in each [SQLite file](../../experiments/results/). Sort by `StartPS` and use `EndPS - StartPS` for the duration in picoseconds. The direct solver launches one kernel. The implicit GEMM solver launches three layout transforms, the convolution and one output transform. Compare the total time for each sequence, then isolate the convolution to see how much the transforms cost.

## Choose a library

| Operation | AMD code objects | NVIDIA trace sources |
| --- | --- | --- |
| Matrix products | [hipBLASLt](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/hipblaslt), [rocBLAS](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/rocblas) | [cuBLAS](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier3/cublas_hgemm), [custom CUTLASS-style GEMM](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier3/cutlass_gemm) |
| Convolution | [MIOpen](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/miopen) | [cuDNN](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier3/cudnn_conv) |
| Fourier transforms | [rocFFT](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/rocfft) | [cuFFT](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier3/cufft_1d) |
| Sparse matrix-vector products | [rocSPARSE](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/rocsparse) | [cuSPARSE](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier3/cusparse_spmv) |

For attention and token processing, see [AITER](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/aiter). Each AMD sample runs a fixed set of kernels chosen by its library. On NVIDIA, [record the CUDA program](../../nvidia/collection/) again when you change the library version or algorithm. The selected kernels may change.

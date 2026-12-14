# rocBLAS on MI300X

This Tier 3 sample launches the original gfx942 kernels selected by
[GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/4ca8a78c3c604d4c3d39cb1b1b32a316eb042de3/tier3/rocblas)
with ROCm 10.2. Its six series each use twelve sizes from [cases.tsv](cases.tsv).

| Operation | Size | Transpose | Batches |
|---|---|---|---|
| FP32 matrix × vector | 32–2048 | N, T | 1 or 8 |
| FP64 matrix × matrix | 16–256 | NN, NT | 1 |

Matrices are square and column-major with leading dimension equal to size.
Vectors have unit increment. Strided batches store matrices and vectors
contiguously. The host uses the physical index across batches with seeds 1
and 2 for the left and right operands, zero output, alpha 1 and beta 0.
All products are multiples of 1/256, so every partial sum fits exactly
even in FP32. The verifier checks every output with exact equality.

## Run

Download the [pinned archive](https://github.com/sarchlab/gpu_benchmarks/releases/tag/tier3-kernels-v1)
once per host. The Go sample verifies the selected file's SHA-256 and
checks its kernel, descriptor and argument layout.

```sh
assets=https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1
export ROCBLAS_CATALOG="$(mktemp -d)"
curl -fsSL "$assets/rocblas-10.2-gfx942.tar.gz" -o "$ROCBLAS_CATALOG/images.tar.gz"
echo "33917cf09d85410efd726818be7b50df19ca91dda8c753da0002e03e768a86fa  $ROCBLAS_CATALOG/images.tar.gz" | shasum -a 256 -c -
tar -xzf "$ROCBLAS_CATALOG/images.tar.gz" -C "$ROCBLAS_CATALOG"
go test ./amd/benchmarks/rocblas -run TestManifest -count=1
go build -o /tmp/rocblas ./amd/samples/rocblas
/tmp/rocblas -gpu mi300x -arch cdna3 -verify -operation sgemv -size 64 -transpose T -batch-count 8
/tmp/rocblas -gpu mi300x -arch cdna3 -timing -disable-rtm -verify -operation dgemm -size 128 -transpose NT
```

## Dispatch selection and calibration

A separate diagnostic run captured the launch dimensions and the argument
bytes of the selected functions. The embedded `solutions.json.gz` contains
25 distinct kernel symbols in three images. It binds the pointer slots
to local buffers at launch. It stores no tensor data, device addresses or
timing measurements.

The no-transpose SGEMV kernel uses implicit HIP launch dimensions from
byte 144, while the transposed kernel uses only the 140 explicit bytes.
Both use workgroup X and Z, with Z in s3 after X in s2. In DGEMM, the
184-byte argument layout references an internal 8 MiB allocation, verified
with `hipMemGetAddressRange`. This is separate from the explicit 32 MiB
workspace. Only selections referencing a given allocation stage it.
The 224 NT solution uses Stream-K flags to coordinate different workgroups.
It requires progress by other workgroups while waiting for a flag.

The FP64 MFMA path uses four FP64 fused operations per output and the
[CDNA3 FP64 register layout](https://github.com/ROCm/amd_matrix_instruction_calculator).
It uses the existing VALU timing model. Independent matrix-core throughput
and reduction rounding outside these exact inputs remain uncalibrated.

Each default release job covers one series with the usual 5.5-hour limit.
The reference uses seven independent, verified kernel traces per case after
vector-add warmup. To rebuild it from the paired collector's JSONL, run

```sh
python3 gpu_perf_scripts/calibration/release/build_rocblas_reference.py \
  --revision 4ca8a78c3c604d4c3d39cb1b1b32a316eb042de3 \
  --dispatches measurements.jsonl --output /tmp/mi300x-rocblas.json.gz
```

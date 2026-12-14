# AITER RMSNorm on MI300X

This Tier 3 sample launches the selected [AITER OPUS kernel](https://github.com/ROCm/aiter/blob/3ac62c8c470be1bb19582c351044d36311e043cf/csrc/include/opus/rmsnorm_opus_kernel.hpp)
from the gfx942 image of the [measured HIP executable](https://github.com/sarchlab/gpu_benchmarks/tree/dcd4b464d9347abe0c8249cfb0ec40faeafe0aee/tier3/aiter_rmsnorm).
The Go host uses its own buffers, device pointers and launch arguments.
It runs without ROCm or a live GPU.

## Workload

`params.json` comes from GPU Benchmarks. The 16 series combine FP16 or
BF16, hidden sizes 1024, 4095, 4096 and 8192, and two modes. Each series
has 34 row counts, including 255, 256 and 257. AITER's `pick_dims` lowers
the workgroup thread budget from 1024 to 256 at 256 rows. The vectorized
kernel handles eight elements per vector. The 4095-wide control selects
the scalar kernel.

Plain mode computes `y = x * rsqrt(mean(x²) + 1e-5) * weight` per row.
Add mode uses `x + residual` for normalization and writes this sum to a
separate output. Inputs use exact multiples of 1/16, with the same seeds,
layout, zeroed outputs, epsilon and weights as the hardware program.
Verification covers all columns of all rows up to 4096 elements and all
columns of the first, middle and last rows otherwise. The residual sum
must be exact. Normalized output uses the HIP host's tolerance of
`t * (1 + abs(expected))` with 0.002 for FP16 and 0.01 for BF16.

## Run from the repository root

```sh
export AITER_RMSNORM_HSACO=/tmp/aiter_rmsnorm.hsaco
curl -fsSL -o "$AITER_RMSNORM_HSACO" \
  https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/aiter-rmsnorm-gfx942-beb5ae198d8b.hsaco
go test ./amd/benchmarks/aiter/rmsnorm -run TestPinnedObject -count=1
go build -o /tmp/aiter_rmsnorm ./amd/samples/aiter_rmsnorm
/tmp/aiter_rmsnorm -arch=cdna3 -gpu=mi300x -timing -verify -disable-rtm \
  -rows=1 -hidden=4095 -dtype=bf16 -mode=add
```

`-object` overrides the environment variable. The sample checks SHA-256
against `kernels.json` before loading. The file pairs each of the eight
selected ELF symbols with its rocprofv3 spelling. To inspect this mapping
after running `make extract` in the paired benchmark, use
`llvm-nm --defined-only .build/aiter_rmsnorm.hsaco` and demangle with
`llvm-cxxfilt`. Select the two scalar types, widths 1 and 8, Gemma false
and the out-of-place template parameter matching add mode. The measured
build used ROCm 10.2.0. Verify the extracted image and its ABI against
the pinned metadata before using a rebuilt image.

## Hardware reference

The MI300X reference uses the median of seven counter-free rocprofv3
kernel traces per configuration, with both GFX limits set to 1680 MHz.
The vector-add clock warmer is excluded from the measured dispatch and
the simulation. The host recreates tensor contents without replaying
the hardware cache state left by warmup. The default release schedules
one 5.5-hour job per series in the Full benchmarks group.

To rebuild the reference, combine the paired collector's validated
dispatch JSONL files into `measurements.jsonl` and run:

```sh
python3 gpu_perf_scripts/calibration/release/build_aiter_rmsnorm_reference.py \
  --revision dcd4b464d9347abe0c8249cfb0ec40faeafe0aee \
  --dispatches measurements.jsonl --output /tmp/mi300x-aiter-rmsnorm.json.gz
```

# Atomic operations on MI300X

From this directory, run one workgroup of 256 threads with eight atomic
operations per thread against a single shared unsigned counter.

```sh
go build .
./atomic_operations -arch=cdna3 -gpu=mi300x -timing -verify \
  -disable-rtm -kernel-only-tracing -report-kernel-dispatches -metric-file-name=timing
```

One launch executes one gfx942 kernel. Use the dispatch duration in
`timing.sqlite3` for comparison. Hardware uses a separate clock warmer
before the measured kernel. The simulator starts with initialized buffers
and measures only the atomic kernel.

| Argument | Values |
| --- | --- |
| `-ops-per-thread` | 8, 64, 512 |
| `-num-blocks` | 1, 512, 4096 |
| `-threads-per-block` | 256 |
| `-atomic-op` | atomicAdd, atomicMin, atomicCAS |
| `-datatype` | uint32, fp32 (add only) |
| `-return-value` | false, true (CAS requires true) |
| `-address-pattern` | shared, private, strided, grouped |
| `-lane-stride-bytes` | 0 for shared, 4 for private and grouped, 16/64/128 for strided |
| `-sharing-degree` | 2, 8, 64 for grouped (multiple blocks only), 1 otherwise |

The sweep has 147 series and 441 cases. Shared targets a single dword.
Private and strided assign each thread its own dword. Grouped maps the
same local thread in each group of consecutive blocks to one dword, as
in split-K accumulation. Every thread repeats its attempts on its assigned
word. Only the stride between counters changes. For example, run strided
FP32 additions with per-thread sums of returned old values.

```sh
./atomic_operations -arch=cdna3 -gpu=mi300x -verify -datatype=fp32 \
  -return-value=true -address-pattern=strided -lane-stride-bytes=16
```

All add variants increment by one. At 2^24 a binary32 counter stops
advancing under round-to-nearest-even. Min starts at UINT32_MAX and
compares against zero. Returning variants accumulate the old value as
an unsigned integer, modulo 2^32. Verification sums the per-thread
results by counter to avoid assuming a particular lane order. Each CAS
attempt reads the word using an atomic add of zero, then conditionally
increments it. Its returned result contributes one to the thread's success
count only on a successful update. Verification checks per-thread bounds,
per-counter success totals, final values and untouched stride padding.

The [MI300X timing model](../../../docs/mi300x-atomics.md) uses wave
packets and a shared buffer for global dword atomics. This benchmark
provides calibration data for its service rates. Large shared cases can
take hours. The release sweep has a separate job budget for each
multi-block series.

## Reproduce the code object

Build [GPU Benchmarks at the measurement revision](https://github.com/sarchlab/gpu_benchmarks/tree/7c9754b837c0506cfe9c4bc5a41f2e19a256c0e9/tier1/atomic_operations/hip)
with ROCm 10.2.

```sh
make -C tier1/atomic_operations/hip PLATFORM=rocm all check-isa
sha256sum tier1/atomic_operations/hip/atomic_operations.hsaco
```

The measured file is embedded in
`amd/benchmarks/microbench/atomicops/atomic_operations.hsaco`.
SHA-256 is `048003d42679a01feb5a7b58322cbeca0477062a5958ae9487f8843a13104a71`.
The [release calibration guide](../../../gpu_perf_scripts/calibration/release/README.md#atomic-operations)
describes collection and pairing.

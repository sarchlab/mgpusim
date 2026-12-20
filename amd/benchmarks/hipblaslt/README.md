# hipBLASLt GEMM on gfx942

This experimental Tier 3 host prepares and submits the actual kernel selected
by hipBLASLt. In the [initial validation sweep](https://github.com/sarchlab/mgpusim/pull/461),
all 980 pinned gfx942 configurations passed output verification in both
functional and timing modes, including the timing retest of the kernel
using `s_sleep`. Verification sampled outputs larger than 4,096 elements.

Each release schedules all 56 series separately. A series can exhaust
its 5.5-hour budget before reaching its largest configurations.

## Inputs and selection

The case list is the same as GPU Benchmarks
[`tier3/hipblaslt_gemm`](https://github.com/sarchlab/gpu_benchmarks/tree/e07407c888ea32fd52d45f4623b108227e76f912/tier3/hipblaslt_gemm).
It contains 980 configurations in 56 series. The scaling parameter is
`-size` in elements. The remaining flags select a series with a fixed shape,
input type, logical row-major transpose, epilogue, and batch count.

| Shape | M | N | K |
|---|---:|---:|---:|
| square | S | S | S |
| tall_skinny | S | 256 | 256 |
| short_wide | 256 | S | 256 |
| large_k | 256 | 256 | S |
| projection | S | 4096 | 4096 |
| qkv | S | 12288 | 4096 |
| ffn_up | S | 11008 | 4096 |
| ffn_down | S | 4096 | 11008 |
| qk | S | S | 128 |
| pv | S | 128 | S |

The Go host generates every input from the physical element index across
batches and the seeds 1 (A), 2 (B), and 3 (column bias). A and B are swapped
for column-major BLAS. The output is also C, initially zero. Alpha is 1 and
beta is 0. The requested accumulation is FP32. The FP8 cases use E4M3 FNUZ
inputs, one FP32 scale of 1 per input, logical NT layout, and FP16 output.
Verification checks all values for outputs of at most 4,096 elements.
Larger outputs use the first, middle, and last rows crossed with the same
three columns in every batch. Both use the HIP program’s tolerances.

## Preparing the code objects

`solutions.json.gz` is a versioned catalog of 393 distinct kernel symbols
and 980 parameter selections from a separate MI300X diagnostic run using
ROCm 10.2.0. It contains launch dimensions in threads, packed scalar
arguments, and the offsets at which to bind the locally allocated matrices,
scratch space, scales, bias, and reduction flags. It contains no GPU virtual
addresses, tensor snapshots, or simulated times. Every selection made one
dispatch. The hipBLASLt handle's internal synchronizer and Stream-K flag
allocations were measured with hipMemGetAddressRange at 25 MiB and 8 MiB,
respectively. Only solutions referencing a given buffer allocate it.
The runtime supplies the trailing alignment padding when the
packed argument bytes stop at the last field.

The executable embeds the solution catalog. Set `-catalog` or
`HIPBLASLT_CATALOG` to the directory containing the extracted gfx942 code
objects (about 1.7 GiB uncompressed). Use Python
3.14 or Python 3 with the zstandard package to extract them from a matching
installation. The helper checks each uncompressed ELF against the SHA-256
in the catalog. After extraction, the files can be copied to a machine
without ROCm.

```sh
python3 amd/benchmarks/hipblaslt/extract.py /opt/rocm/lib/hipblaslt/library/gfx942 /tmp/gfx942-lt
export HIPBLASLT_CATALOG=/tmp/gfx942-lt
go test ./amd/benchmarks/hipblaslt -run TestExtractedObjects -count=1 -v
go build -o /tmp/hipblaslt_gemm ./amd/samples/hipblaslt_gemm
/tmp/hipblaslt_gemm -arch cdna3 -gpu mi300x -size 64 -shape square -dtype fp16 -transpose NN -verify
```

The optional loader test checks code selection and argument sizes without
executing kernels. The last command exercises the functional emulator.
Add `-timing -disable-rtm -kernel-only-tracing -report-kernel-dispatches`
for timing mode. The supported MFMA forms use VGPR inputs and
VGPR or AGPR accumulators, FP32 accumulation, and the existing VALU timing path.
The 16×16 tiles use K depths of 4 for FP32, 16 for FP16 and BF16, and 32
for FP8. The 32×32 tiles use a depth of 8 for FP16 and BF16.
The model does not reproduce internal reduction rounding or model the
matrix pipeline’s latency and throughput separately. Treat simulated
times as uncalibrated. D16 loads model SRAM ECC enabled, with the unused
half cleared. The workgroup IDs follow reserved kernarg user SGPRs.
Simulation starts at the compatibility prologue, without hardware
preloading. The pinned VOP3 FMAC and MAX instructions use no clamp
or source negation. Coverage of these forms does not establish support
for other modifier combinations, including negating the FMAC accumulator.

## Tail reads and split-K synchronization

Tensile can issue loads for a partial last K tile before masking the
unused values. Scalar offsets fall outside the raw buffer bounds check
in section 9.1.5.1 of the [MI300 ISA guide](https://www.amd.com/content/dam/amd/en/documents/instinct-tech-docs/instruction-set-architectures/amd-instinct-mi300-cdna3-instruction-set-architecture.pdf).
For example, the size-32 FP16 PV kernel loads B using scalar offsets
through row 112 and lane offsets through row 15 of each group. The
host reserves the remainder of that K tile after the last batch of
each input, using the stored K stride and the [DepthU encoded in the
selected kernel name](https://rocm.blogs.amd.com/artificial-intelligence/reverse-hipblaslt-tensilelite/README.html).
This private tail isolates reads within the last K tile from adjacent
allocations, including future launch arguments. Logical matrix sizes,
upload sizes, strides, and verification are unchanged. The runtime still
assumes that a kernel accesses only its own allocations. Reads beyond
the reserved tail can cache stale data for subsequent allocations.

The MI300X timing platform shares [sector buffers](../../../docs/mi300x-atomics.md)
between coherent scalar dword loads, stores, decrement atomics and
GLOBAL dword atomics. Ordered operations on one sector can see buffered
updates while other sectors are in flight. The buffers retain ownership
through the publication acknowledgment. Their translators use the L2 TLB
and shared MALL. This models the split-K counter protocol within a GPU.
Only operations routed through this unit participate in that ordering.
Ordinary cached scalar or vector loads may still hold older values.
It does not provide arbitrary physical alias detection, multi-GPU atomic
ordering or a separate calibration of scalar decrement throughput.
S_SLEEP uses the upper bound
of the documented delay interval.

## Release calibration

The independent library reference is
`gpu_perf_scripts/calibration/release/mi300x-hipblaslt.json.gz`.
Its 56 jobs have the standard 19,800-second limit per series. Only hipBLASLt
jobs download the [pinned ROCm 10.2 archive](https://github.com/sarchlab/gpu_benchmarks/releases/tag/tier3-kernels-v1)
and verify its SHA-256 before extracting and checking all 22 code objects.
The calibration report lists these measurements under Full benchmarks.
To check the plan,
run `python3 -m unittest test_hipblaslt_reference` from that directory
in the calibration environment.

The hardware timings are independent of the diagnostic selection run.
Concatenate the disjoint `collect.py` output files for the measured
GPU Benchmarks revision into one JSONL file. The builder validates the
complete case set and seven observations per dispatch. It checks all
6,860 launch identities and grid and workgroup dimensions against the
selected solutions. To rebuild the reference, use the GPU Benchmarks
revision linked above.

```sh
python3 gpu_perf_scripts/calibration/release/build_hipblaslt_reference.py \
  --revision "$GPU_BENCHMARKS_REVISION" --dispatches measurements.jsonl \
  --output /tmp/mi300x-hipblaslt.json.gz
```

The host uses the same initialized operands
as hardware. The hardware-only vector-add clock warmer and profiler markers
are excluded from the simulated workload.

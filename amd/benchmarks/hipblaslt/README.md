# hipBLASLt GEMM on gfx942

This experimental Tier 3 host prepares and submits the actual kernel selected
by hipBLASLt. The 64×64×64 FP16 NN case with one batch and no
epilogue passes verification in functional and timing modes. Other cases
may require additional ISA support. The default release calibration keeps
these jobs disabled.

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

The external vendor code objects total about 1.7 GiB uncompressed. Use Python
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
for timing mode. The supported MFMA form uses VGPR inputs and
AGPR accumulators, FP32 accumulation, and the existing VALU timing path.
The model does not reproduce internal reduction rounding or model the
matrix pipeline’s latency and throughput separately. Treat simulated
times as uncalibrated. D16 loads model SRAM ECC enabled, with the unused
half cleared. The workgroup IDs follow reserved kernarg user SGPRs.
Simulation starts at the compatibility prologue, without hardware
preloading.

## Offline timing reference

The independent library reference is
`gpu_perf_scripts/calibration/release/mi300x-hipblaslt.json.gz`.
Its 56 jobs have the standard 19,800-second limit per series. The
`library` group is deliberately absent from the release workflow until
the ISA can run the kernels and verify their output. To check the plan,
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

Run the independent planner checks before enabling the library group in
the default release workflow. The host uses the same initialized operands
as hardware. The hardware-only vector-add clock warmer and profiler markers
are excluded from the simulated workload.

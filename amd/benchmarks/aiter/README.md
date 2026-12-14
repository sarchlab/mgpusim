# AITER RoPE and SiLU and Mul on MI300X

These two Tier 3 samples run the original gfx942 code objects extracted from
the [paired HIP executables](https://github.com/sarchlab/gpu_benchmarks/tree/8da543c4266e6af1859c01a7811fd7cb42f510cd/tier3).
The Go hosts generate data and launch the selected kernel directly. See
[RMSNorm](rmsnorm/README.md) for the normalization workloads.

## Configurations

Each sample has four series combining two shapes and FP16 or BF16. Each
series sweeps 21 row counts from 1 to 2048 in the paired `params.json`.

- `aiter_rope` rotates 8 or 32 attention heads per token. The
  [cached forward kernel](https://github.com/ROCm/aiter/blob/3ac62c8c470be1bb19582c351044d36311e043cf/csrc/kernels/rope/rope_common.h)
  reads an int32 position per token and FP32 sine and cosine tables.
  Each 128-channel head pairs channels j and j+64 (NEOX). The angle is
  `position * 10000^(-j/64)`. Four waves process up to four tokens in a
  256-thread workgroup. The last workgroup may be partial.
- `aiter_silu_and_mul` reads the gate and up halves of a contiguous row
  and computes `gate / (1 + exp(-gate)) * up`. Output widths 4096 and
  11008 both use the [unclipped activation kernel](https://github.com/ROCm/aiter/blob/3ac62c8c470be1bb19582c351044d36311e043cf/csrc/kernels/activation_kernels.cu)
  with vector width eight and 512 threads per row.

Inputs use the same index hash as RMSNorm, seed 1, scaled by four to
give exact multiples of 1/4 in [-2, 2]. Verification checks every value up
to 4096 output elements and all columns of the first, middle and last rows
otherwise. The absolute tolerance is `t * (1 + abs(reference))` with
`t = 0.002` for FP16 and `0.01` for BF16.

## Run from the repository root

```sh
assets=https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1
export AITER_ROPE_HSACO=/tmp/aiter_rope.hsaco
export AITER_SILU_AND_MUL_HSACO=/tmp/aiter_silu_and_mul.hsaco
curl -fsSL -o "$AITER_ROPE_HSACO" "$assets/aiter-rope-gfx942-2072533441a2.hsaco"
curl -fsSL -o "$AITER_SILU_AND_MUL_HSACO" "$assets/aiter-silu-and-mul-gfx942-f2cbc81cf1bb.hsaco"
go test ./amd/benchmarks/aiter -run TestPinnedObjects -count=1
go run ./amd/samples/aiter_rope -arch cdna3 -gpu mi300x -disable-rtm \
  -timing -verify -rows 7 -heads 32 -dtype bf16
go run ./amd/samples/aiter_silu_and_mul -arch cdna3 -gpu mi300x -disable-rtm \
  -timing -verify -rows 7 -width 11008 -dtype fp16
```

The optional `-object` flag overrides the environment variable. Each
`kernels.json` pins the ELF SHA-256 and maps the selected FP16 and BF16
symbols from `llvm-nm --defined-only` to their exact rocprofv3 names.
ROCm 10.2 emitted demangled RoPE names and mangled SiLU names. The
`llvm-readobj --notes` records have 100 bytes of explicit RoPE
arguments and 24 bytes of explicit SiLU arguments followed by 256
implicit bytes.

## Calibration

The release planner assigns each series a separate 5.5-hour job.
Hardware timings are medians of seven counter-free rocprofv3 kernel
traces per point at a requested 1680 MHz. The vector-add clock warmer
is excluded from measured dispatches. Simulation does not reproduce its
cache state.

To rebuild a reference, supply the corresponding hardware collector's
validated JSONL. For SiLU use `--sample aiter_silu_and_mul` and output
`mi300x-aiter-silu-and-mul.json.gz`.

```sh
python3 gpu_perf_scripts/calibration/release/build_aiter_reference.py \
  --sample aiter_rope --revision 8da543c4266e6af1859c01a7811fd7cb42f510cd \
  --dispatches measurements.jsonl --output /tmp/mi300x-aiter-rope.json.gz
```

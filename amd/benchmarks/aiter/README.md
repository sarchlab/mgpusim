# AITER inference kernels on MI300X

The RoPE and SiLU and Mul Tier 3 samples run the original gfx942 code objects extracted from
the [paired HIP executables](https://github.com/sarchlab/gpu_benchmarks/tree/8da543c4266e6af1859c01a7811fd7cb42f510cd/tier3).
The Go hosts generate data and launch the selected kernel directly. See
[RMSNorm](rmsnorm/README.md) for the normalization workloads.

## RoPE and SiLU and Mul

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

### Run from the repository root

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

### Calibration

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

## Causal prefill and paged decode

Both attention samples execute the original
[AITER v0.1.32 gfx942 objects](https://github.com/ROCm/aiter/tree/3ac62c8c470be1bb19582c351044d36311e043cf/hsa/gfx942)
used by [GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/ce38e27fbbb478e021eb2c8631bef69a9aa23d5d/tier3).
The pinned URL, SHA-256, kernel symbol and rocprofv3 name for each image
are in the corresponding `kernels.json`. Both workloads use BF16, eight
query heads and 128 channels per head.

- `aiter_flash_attention` runs causal self-attention on one sequence
  with one or eight KV heads. Two series sweep 18 lengths from 16 to
  512 tokens. Each head launches one workgroup of 512 threads.
- `aiter_paged_attention` runs one decode query per sequence, with one
  KV head. Batches of one and four each sweep 24 context lengths from 1 to
  2048 tokens. Each sequence launches one workgroup of 256 threads.
  Physical KV pages hold 16 tokens. They are ordered in reverse and
  interleaved across sequences. K uses [block, channel/8, token, 8],
  V uses [block, token/8, channel, 8], with zero-filled tail slots.

Input values use twice the RMSNorm amplitude, with seeds 1, 2 and 3
for Q, K and V. Verification computes scaled dot products and a stable
softmax independently of the packed buffers. It checks all heads and
channels of the first, middle and last queries for prefill and every
output for decode, with tolerance `0.015 * (1 + abs(reference))`.

Direct buffer loads use ordinary vector memory requests and write
their responses into workgroup LDS at the M0 offset captured on issue.
The timing model uses the existing TD writeback width for these returns
and does not separately arbitrate their LDS bank usage. The scheduler
advances past `s_setprio` without changing the wave's issue priority.
These are limitations when interpreting the timings.

```sh
base=https://raw.githubusercontent.com/ROCm/aiter/3ac62c8c470be1bb19582c351044d36311e043cf/hsa/gfx942
export AITER_FLASH_ATTENTION_HSACO=/tmp/aiter_flash_attention.hsaco
export AITER_PAGED_ATTENTION_HSACO=/tmp/aiter_paged_attention.hsaco
curl -fsSL -o "$AITER_FLASH_ATTENTION_HSACO" "$base/fmha_v3_fwd/MI300/fwd_hd128_bf16_causal_rtne.co"
curl -fsSL -o "$AITER_PAGED_ATTENTION_HSACO" "$base/pa/pa_bf16_noquant_gqa8_1tg_4w.co"
go test ./amd/benchmarks/aiter -run TestAttentionShape -count=1
go run ./amd/samples/aiter_flash_attention -arch cdna3 -gpu mi300x -disable-rtm   -timing -verify -tokens 16 -kv_heads 8
go run ./amd/samples/aiter_paged_attention -arch cdna3 -gpu mi300x -disable-rtm   -timing -verify -context 17 -batch 4
```

Rebuild the two references with the same builder as above, the respective
sample names and the revision of the hardware launchers. Each input file
contains seven validated kernel trace dispatches per configuration.

```sh
python3 gpu_perf_scripts/calibration/release/build_aiter_reference.py   --sample aiter_flash_attention --revision ce38e27fbbb478e021eb2c8631bef69a9aa23d5d   --dispatches flash.jsonl --output /tmp/mi300x-aiter-flash-attention.json.gz
python3 gpu_perf_scripts/calibration/release/build_aiter_reference.py   --sample aiter_paged_attention --revision ce38e27fbbb478e021eb2c8631bef69a9aa23d5d   --dispatches paged.jsonl --output /tmp/mi300x-aiter-paged-attention.json.gz
```

## Per-token quantization and MoE routing

Both hosts use the gfx942 code objects extracted from the
[measured AITER v0.1.32 executables](https://github.com/sarchlab/gpu_benchmarks/tree/f38941819a68d9702f2575fd98c824b81fc344df/tier3).
The eight series sweep powers of two from 1 to 2048 BF16 token rows.
Each series records one dispatch per configuration. Matching uses the
specific kernel selected at that row count and its launch dimensions.

- `aiter_per_token_quant` quantizes each row of 1024, 4096 or 8192 values
  into FP8 E4M3 FNUZ or INT8. Input levels from -17 to 17 repeat across
  the row, scaled by one of 1/16, 1/8, 1/4 and 1/2. Each FP32 scale equals
  the row's maximum absolute value divided by 240 or 127. Verification
  checks each scale within relative tolerance 1e-6 and every output byte
  exactly, using nearest-even for FP8 and truncation for INT8.
  At width 1024 and 256 or more rows, a 256-thread workgroup handles
  four rows. Otherwise each workgroup handles one row.
- `aiter_moe_topk` applies softmax to a permutation of distinct logits
  for 8 or 64 experts, selects the two best and renormalizes their
  weights. Verification checks both expert IDs in order and both FP32
  weights to absolute tolerance 1e-5 for every row. A 64-thread
  workgroup handles one row below 1024 rows, then 8 or 16 rows for
  8 or 64 experts respectively. The 8-expert kernel requests 32 bytes
  of dynamic LDS per row in its workgroup.

```sh
assets=https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1
export AITER_PER_TOKEN_QUANT_HSACO=/tmp/aiter_per_token_quant.hsaco
export AITER_MOE_TOPK_HSACO=/tmp/aiter_moe_topk.hsaco
curl -fsSL -o "$AITER_PER_TOKEN_QUANT_HSACO" "$assets/aiter-per-token-quant-gfx942-f8eb4ccb730b.hsaco"
curl -fsSL -o "$AITER_MOE_TOPK_HSACO" "$assets/aiter-moe-topk-gfx942-10dacf17fd2f.hsaco"
go test ./amd/benchmarks/aiter -run TestTokenGeometry -count=1
go run ./amd/samples/aiter_per_token_quant -arch cdna3 -gpu mi300x -disable-rtm -timing -verify -rows 1 -width 1024 -dtype fp8
go run ./amd/samples/aiter_moe_topk -arch cdna3 -gpu mi300x -disable-rtm -timing -verify -rows 1 -experts 8 -dtype bf16
```

Rebuild the references with `build_aiter_reference.py` as above, using
the sample name and revision `f38941819a68d9702f2575fd98c824b81fc344df`
with 504 quantization and 168 routing dispatches in separate JSONL files.

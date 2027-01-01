# TinyStories and SmolLM2 inference on gfx942

The Go host submits the native GPU Benchmarks launch plan to one queue. Prefill
produces the first token. Decode consumes the preceding GPU token IDs and extends
the same contiguous KV allocation. The host reads the tokens in generation-step
order after the last dispatch. Only weights and pretokenized prompts are loaded
as tensor inputs. Activations, attention and sampling all execute on the GPU.

| Sample | Nominal model sizes | Prompt lengths |
|---|---|---|
| `tinystories_inference` | 260000, 15000000 | 16, 64, 256 |
| `tinystories_inference` | 42000000, 110000000 | 16, 64, 256, 1024 |
| `smollm2_inference` | 135000000, 360000000 | 16, 64, 256, 1024 |

Each combination supports batches 1, 4, 16 and 64 and precisions `fp16`,
`bf16` and `fp8`. FP8 uses E4M3 FNUZ, prequantized linear weights,
per-row activation quantization during generation, FP32 accumulation and
BF16 for the remaining operations. The 264 cases generate up to eight
tokens each. For context limit L and prompt length C the count is
`min(8, L-C+1)`. A prompt filling the model context still generates one token.

## Local execution

Use the matching launch plans and input preparation revision listed below.
The bundle contains `plans/<id>.json`, `images/<sha256>.co`, `inputs/` and
`expected/<id>.json`. For a fresh collection, copy the native collector's
`expected/` directory into the bundle. Each plan pins the input and image
checksums. To prepare the first TinyStories case from upstream checkpoints,
run these commands from the pinned GPU Benchmarks tree in a Python 3.12
virtual environment. Pass additional IDs for a larger run.

```sh
cd tier5/llama_common
python -m pip install -r requirements.txt
python weights.py --bundle "$TIER5_BUNDLE" --ids 0
```

From the MGPUSim root with `TIER5_BUNDLE` set to that directory, run

```sh
go build -o /tmp/tiny ./amd/samples/tinystories_inference
go build -o /tmp/smol ./amd/samples/smollm2_inference
/tmp/tiny -arch=cdna3 -gpu=mi300x -disable-rtm -verify \
  -model-size=260000 -precision=fp16 -batch=1 -context=16
```

For a shorter functional check, add `-tokens=2` where the plan permits it.
Timing runs use all planned steps. Add `-timing -kernel-only-tracing
-report-kernel-dispatches -flush-kernel-dispatches -metric-file-name=timing`.
The last options commit each completed application dispatch in `timing.sqlite3`.
The simulator reserves a 16 GiB address range per device for large KV and
prefill workspaces. The maximum grid has yet to be validated at this size.

With `-verify`, every returned logit must be finite and the GPU token must
select the first maximal logit. Each batch row is then compared with the
hardware. The simulated score of the reference token must lie within
`t * (1 + abs(reference))` of both the hardware score and the simulated
maximum. The GPU may therefore select another token when the two scores are
nearly tied. Later steps of that row have different inputs and are not
compared. Finally, the mean of `abs(error) / (1 + abs(reference))` over all
compared scores of the case may not exceed `m`. A case with a single compared
score must meet `m`.

| Precision | One score, `t` | Mean, `m` |
|---|---:|---:|
| FP16 | 0.01 | 0.003 |
| BF16 | 0.05 | 0.015 |
| Mixed FP8 | 0.1 | 0.035 |

Rounding sets these limits. On the same prompt, MI300X scores differ between
batch sizes by up to 0.007 for FP16 and 0.045 for BF16 in this measure.
FP8 hardware scores do not vary with batch size, but per-row quantization
amplifies small differences. Changing only the last bit of the emulator's
exponentials and reciprocal square roots moves FP8 scores by as much as the
simulator differs from the hardware. The mean limits lie above the means seen
in those two comparisons and below the means of trials with deliberately broken
matrix and conversion instructions.

The check can miss errors as small as normal rounding differences. In our
trials, exponentials and reciprocal square roots that were 0.4% too large
passed in six of seven BF16 and FP8 cases. Instruction tests must cover such
errors.

Verification data never enters a kernel. The gfx942 pack path models the wave's
`MODE.FP16_OVFL` setting for FP8 conversions, including saturation of infinities.
Other mode register fields remain unsupported.

For CDNA3 matrix instructions, the emulator aligns FP16 and BF16 products
in groups of eight. FP8 uses groups of sixteen with separate even and odd
partial sums. The implementation follows the rounding models in
[MMA-Sim](https://arxiv.org/abs/2511.10909) and
[Accurate Models of AMD Matrix Cores](https://arxiv.org/abs/2609.14845).
Mixed-input fused multiply-adds with a half-precision destination round
directly to FP16. These rules do not guarantee bitwise agreement for an
entire inference run. In particular, the simulator uses host math for
exponentials and reciprocal square roots.

## Calibration inputs

The default MI300X reference covers the entire grid. The 264 cases span
96 series at fixed precision, batch and prompt length. Each TinyStories
series varies model size across two or four models depending on the
context limit. Each SmolLM2 series includes both models.

| Manifest IDs | Model | Cases | Measured dispatches |
|---|---|---:|---:|
| 0–35 | TinyStories 260K | 36 | 19,044 |
| 36–71 | TinyStories 15M | 36 | 16,016 |
| 72–119 | TinyStories 42M | 48 | 30,948 |
| 120–167 | TinyStories 110M | 48 | 45,748 |
| 168–215 | SmolLM2 135M | 48 | 143,792 |
| 216–263 | SmolLM2 360M | 48 | 153,264 |
| Total | | 264 | 408,812 |

The [v2 gfx942 archive](https://github.com/sarchlab/gpu_benchmarks/releases/download/tier5-kernels-v2/tier5-10.2-gfx942.tar.gz)
contains all 264 plans, 86 code objects, the matching verification outputs,
notices and checksums. Its SHA-256 is
`5a4b8a9a36972178df3d95381ff95cd60aa783f1a96f92dec50ca00198b4c579`.
Extract it into `$TIER5_BUNDLE`. Use GPU Benchmarks commit
`34ab3684bc44d91055f6fd7ac02df4c31b8bbb5f` to prepare the inputs for
both benchmarks. The archive excludes model weights. Each plan pins the
exact packed input bytes. The simulator checks them before submission.

To rebuild the reference, set `$ARCHIVE` to the downloaded tarball. Supply
the four measured dispatch files in collection order. The first two cover
TinyStories IDs 0, 3, 12, 15 and 24 and SmolLM2 ID 168, respectively. The
remaining two cover 107 cases without hipBLASLt and 151 cases with it.
Run from the MGPUSim root with Python 3.12.

```sh
cd gpu_perf_scripts/calibration/release
initial=550f12e998e6d769c8e2c7a0fa78d0dd81c5bade
weights=34ab3684bc44d91055f6fd7ac02df4c31b8bbb5f
lt=7ce9904e44fc602959edf0b348e8399c72e8eb9b
python3 build_tier5_reference.py --archive "$ARCHIVE" \
  --collection "$initial" "$TINY_JSONL" --collection "$weights" "$SMOL_JSONL" \
  --collection "$weights" "$NOLT_JSONL_GZ" --collection "$lt" "$LT_JSONL_GZ" \
  --weights-revision "$weights" --output mi300x-tier5.json.gz
```

Each collection names the GPU Benchmarks commit that produced its plans.
The reference records the SHA-256 of each uncompressed dispatch file.
The builder requires all 264 cases by default. For a partial collection,
pass the exact manifest IDs with `--ids`. Regenerate the embedded manifest
from GPU Benchmarks with
`python3 tier5/llama_common/cases.py | gzip -n > "$MGPUSIM/amd/benchmarks/tier5/cases.jsonl.gz"`.

The MI300X collection requested a 1680 MHz core clock. It recorded seven
vector-warmed runs per case using counter-free rocprofv3 kernel tracing.
The converter checks the symbol, geometry and launch order and records
the median time in ns for each dispatch. The historical Full workflow
allocated a 5.5-hour GitHub job per series and retained the matching
prefix of completed dispatches on timeout.

Current [release calibration](../../../gpu_perf_scripts/calibration/release/README.md)
runs one configuration per task. Each simulation attempt has 24 hours
after setup. A timeout fails the attempt. Only complete, verified launch
sequences contribute results.

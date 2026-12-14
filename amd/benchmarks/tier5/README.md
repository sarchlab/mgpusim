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

With `-verify`, every returned logit must be finite. The GPU token must
select the first maximal logit and match the reference token exactly. The
absolute score error may be at most `t * (1 + abs(reference))`, with
`t = 0.002` for FP16 and `0.01` for BF16 and mixed FP8. A token mismatch
reports the simulated score of the reference token to expose ties. Verification
data never enters a kernel. The gfx942 pack path models the wave's
`MODE.FP16_OVFL` setting for FP8 conversions, including saturation of infinities.
Other mode register fields remain unsupported.

## Calibration inputs

The default MI300X reference includes six measured cases. All use a
16-token prompt and generate eight tokens. The IDs refer to the full
264-case manifest.

| ID | Model | Precision | Batch | Dispatches |
|---:|---|---|---:|---:|
| 0 | TinyStories 260K | FP16 | 1 | 473 |
| 3 | TinyStories 260K | FP16 | 4 | 473 |
| 12 | TinyStories 260K | BF16 | 1 | 473 |
| 15 | TinyStories 260K | BF16 | 4 | 473 |
| 24 | TinyStories 260K | FP8 | 1 | 641 |
| 168 | SmolLM2 135M | FP16 | 1 | 2,673 |

The [gfx942 archive](https://github.com/sarchlab/gpu_benchmarks/releases/download/tier5-kernels-v1/tier5-10.2-gfx942.tar.gz)
contains six plans, 29 code objects, the matching verification outputs,
notices and checksums. Its SHA-256 is
`a244224a517ea3935ff818c953947ffddb58c18c59636b2578b974ae13255bd3`.
Extract it into `$TIER5_BUNDLE`. Use GPU Benchmarks commit
`34ab3684bc44d91055f6fd7ac02df4c31b8bbb5f` to prepare the inputs for
either model. The archive excludes model weights. Each plan pins the exact
packed input bytes. The simulator checks them before submission.

To rebuild the reference, set `$ARCHIVE` to the downloaded tarball and
`$TINY_JSONL` and `$SMOL_JSONL` to the original measured dispatch files.
Run from the MGPUSim root with Python 3.12.

```sh
cd gpu_perf_scripts/calibration/release
tiny=550f12e998e6d769c8e2c7a0fa78d0dd81c5bade
smol=34ab3684bc44d91055f6fd7ac02df4c31b8bbb5f
python3 build_tier5_reference.py --archive "$ARCHIVE" \
  --collection "$tiny" "$TINY_JSONL" --collection "$smol" "$SMOL_JSONL" \
  --weights-revision "$smol" --ids 0 3 12 15 24 168 \
  --output mi300x-tier5.json.gz
```

Each collection names the GPU Benchmarks commit that produced its plans.
The builder requires exact coverage of the listed IDs. Omitting `--ids`
requires all 264 cases. Regenerate the embedded manifest from GPU Benchmarks
with `python3 tier5/llama_common/cases.py | gzip -n > "$MGPUSIM/amd/benchmarks/tier5/cases.jsonl.gz"`.

The MI300X collection requested a 1680 MHz core clock. It recorded seven
vector-warmed runs per case using counter-free rocprofv3 kernel tracing.
The converter checks the symbol, geometry and launch order and records
the median time in ns for each dispatch. Release CI gives each measured
series a dedicated 5.5-hour job in Full. On timeout it retains the matching
prefix of completed dispatches. All points keep timeout status, with null
simulator values for unfinished calls so a partial trace cannot form a
program total.

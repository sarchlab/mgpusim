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

Use the same GPU Benchmarks revision and bundle that produced the hardware
measurements. The bundle contains `plans/<id>.json`, `images/<sha256>.co`,
`inputs/` and `expected/<id>.json`. The native collector writes `expected/`
in its output directory. Copy those verified token and maximum-score files
into the bundle. The plan pins each input and image by SHA256. Generate local
inputs from upstream checkpoints with that revision's
`tier5/llama_common/weights.py --bundle "$TIER5_BUNDLE" --ids 0` for the
first TinyStories case, or pass the IDs needed for a larger run.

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

Regenerate the embedded manifest from the matching GPU Benchmarks tree
with `python3 tier5/llama_common/cases.py | gzip -n > "$MGPUSIM/amd/benchmarks/tier5/cases.jsonl.gz"`.
Build the release reference from the full verified collection with

```sh
cd gpu_perf_scripts/calibration/release
python3 build_tier5_reference.py --bundle "$TIER5_BUNDLE" \
  --dispatches "$MEASUREMENTS_JSONL" --revision "$GPU_BENCHMARKS_REVISION" \
  --archive-sha256 "$ARCHIVE_SHA256" --output mi300x-tier5.json.gz
```

The converter checks all cases and seven vector-warmed runs per dispatch,
including symbol, geometry and order, and uses median kernel time in ns.
The archive for `tier5-kernels-v1/tier5-10.2-gfx942.tar.gz` contains the
plans, code objects, case list and verified output summaries. CI prepares
weights and prompt files separately from the pinned upstream sources.
The intended release grouping is 96 dedicated 5.5-hour jobs in Full
benchmarks, each varying nominal model size at fixed precision, batch and
context. On timeout, only the matching prefix of committed dispatches retains
simulated durations. All points keep timeout status, with null simulator
values for unfinished calls so a partial trace cannot form a program total.

A measured Tier 5 baseline and its registration in the default release
source list are still pending. The planner test uses only local fixtures.

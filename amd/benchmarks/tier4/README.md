# Tier 4 GPU DSL benchmarks

The Go host runs the same gfx942 code objects as the
[GPU Benchmarks DSL sweep](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier4/dsl).
It needs no local GPU, Python interpreter or DSL compiler. The sweep includes
1,834 Triton, 618 FlyDSL and 240 TLX cases across 13 operations. The
[case list](cases.jsonl.gz) records each zero-based ID, DSL, operation,
scaling size and fixed parameters.

## Run a case

Run the following from the repository root. The archive contains the
launch catalog and the code objects addressed by their SHA-256 digests.

```sh
export TIER4_CATALOG="$(mktemp -d)"
asset=tier4-10.2-gfx942.tar.gz
curl -fL "https://github.com/sarchlab/gpu_benchmarks/releases/download/tier4-kernels-v1/$asset" -o "$TIER4_CATALOG/$asset"
echo "2a00382563cb49b2dea83d423496fc72c2564ef4bb584550b1f756d304693118  $TIER4_CATALOG/$asset" | shasum -a 256 -c -
tar -xzf "$TIER4_CATALOG/$asset" -C "$TIER4_CATALOG"
go test ./amd/benchmarks/tier4 -run TestCatalogBindings
go run ./amd/samples/tier4 -case=0 -arch=cdna3 -gpu=mi300x -verify -timing -disable-rtm
```

Case 0 runs a 1,024-element FP16 Triton vector addition. Omit `-timing`
for functional emulation. The release planner supplies `-plan-sha256` to
require the exact launch plan used for each hardware measurement.

## Data and checks

The host generates inputs using the Tier 3 deterministic values and reads
integer routing metadata from the plan. Each launch uses the captured grid,
workgroup, dynamic LDS and argument bytes with device pointers rebound to
the simulation allocations. Workspaces and outputs start at zero. One case
can issue multiple kernels, for example a staged reduction or attention
backward pass. The host checks every result for finiteness, then compares up to
64 positions per output against
independent CPU calculations with per-output tolerances. Sampling can miss
localized errors.

Split-K uses native global FP32 atomic adds. Timing uses the existing
serialized atomic service, which bypasses private caches. This can
overestimate run times for highly concurrent atomic streams. The suite
checks functional outputs separately from timing accuracy.

## Rebuild the release inputs

Use the published catalog. The compiled kernels and plans come from
GPU Benchmarks `3f811bdcb0f21b86c53d4f0118c8101f81abcacf`. The CPU reference
for the BF16 attention key gradient in case 2499 was corrected in
`63109cf7d37dc560674198c85c571e6abae88139`. That case was remeasured
with unchanged device code. The catalog index pins the reference source
and every launch plan by digest.

From the MGPUSim root, regenerate the case list and join the seven hardware
repetitions to each plan.

```sh
GPU_BENCHMARKS_SHA=3f811bdcb0f21b86c53d4f0118c8101f81abcacf
python3 "$GPU_BENCHMARKS/tier4/dsl/cases.py" | gzip -n >amd/benchmarks/tier4/cases.jsonl.gz
release=gpu_perf_scripts/calibration/release
python3 "$release/build_tier4_reference.py" --catalog "$TIER4_CATALOG" \
  --dispatches "$RESULTS/measurements.jsonl" --revision "$GPU_BENCHMARKS_SHA" \
  --output "$release/mi300x-tier4.json.gz"
```

Each hardware time is the median counter-free rocprofv3 kernel trace
duration for that dispatch, after a vector-add clock warmup. The report
lists these measurements under Full benchmarks. Each of the 216 series
has its own 5.5-hour simulation budget in the default MI300X release
workflow.

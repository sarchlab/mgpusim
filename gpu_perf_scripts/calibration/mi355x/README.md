# MI355X Tier 1 and 2 calibration inputs

The [release workflow](../release/README.md) selects this reference for
MI355X. Use `-arch=cdna4 -gpu=mi355x -timing` with a listed sample and
its case arguments. The simulator models a fixed 1,875 MHz clock. Compare
with the raw trace medians first. Generating this reference requires no
simulation or database.

| Matched workload | Benchmarks | Configurations | Timed dispatch positions |
| --- | ---: | ---: | ---: |
| Tier 1 (`micro`) | 10 | 1,017 | 1,017 |
| Tier 2 (`full`) | 34 | 2,039 | 454,469 |

The [reference](reference.json.gz) uses the union of the MI300X
[v1.2](../release/mi300x-v1.2.json.gz), [code fetch](../release/mi300x-code-fetch-latency.json.gz)
and [empty kernel](../release/mi300x-empty-kernel.json.gz) templates.
Each configuration has seven successful, vector-warmed MI355X runs from
GPU Benchmarks [v1.3.2](https://github.com/sarchlab/gpu_benchmarks/tree/508b9eb2fcded9779d7cd73b6032225a2376bd49),
ROCm 7.2.4, `rocprofv3 --kernel-trace`, with CPU verification off and
unclamped graphics clocks.

**3,045 configurations** match the MI300X sequence of names, grids and
workgroups exactly. In **11 D2D copies** (4–4,096 MiB) grid X changed
from 155,648 to 131,072, with workgroup X still 512. Each is marked
`different_grid` and retains its MI355X grid. The two smaller copies match.
All 13 copies use the runtime's `__amd_rocclr_copyBuffer`. The HIP benchmark
invokes the runtime and supplies no source for that kernel. These points
are marked `runtime_only` in the [kernel report](kernels.tsv) and excluded
from binary and ISA coverage. The current MI300X host uses a 304-group cap.
The MI355X host caps launches at 256 groups and uses the existing ROCclr
copy port rebuilt for gfx950. It approximates the runtime kernel. The
original binary was unavailable.

## Reading the reference

Each series holds the benchmark, kind, sample, axis, fixed parameters and
cases. Join to the templates by `case`, never series index. `collection_case`
is the benchmark-local plan number. `args` come from the MI300X sample.
The historical `cache_latency` name maps to `pointer_chasing_scalar`.
For example, from the repository root, read the unadjusted duration in ns
and the independent estimate at 1,875 MHz.

```sh
python3 - <<'PY'
import gzip, json
with gzip.open("gpu_perf_scripts/calibration/mi355x/reference.json.gz") as f:
    ref = json.load(f)
for series in ref["series"]:
    for case in series["cases"]:
        measured_ns = sum(row[-1] for row in case["launches"])
        estimate = case["clock_estimate"]
        print(series["benchmark"], case["case"], measured_ns,
              estimate["normalized_ns_1875mhz"], estimate["sampled_dispatches"])
PY
```

- Each `launches` entry is `[kernel, gx, gy, gz, wx, wy, wz, median_ns]`.
  The reducer selects the template's timed symbols in dispatch ID order on
  one queue, verifies the warmup, drops the same-symbol pointer-chain primer
  and checks signatures and resources across all seven repetitions.
  Sum the medians by position for the measured case duration.
- `clock_estimate` is a sensitivity analysis. Interpolate mean GFXCLK
  linearly between samples on the boot-time axis. Integrate over each
  dispatch in MHz × ns, divide by 1,000 for cycles, then take the median
  across runs for each position and sum. `effective_mhz` divides estimated
  cycles by measured microseconds. `normalized_ns_1875mhz` multiplies those
  cycles by 1,000/1,875. This assumes **all** elapsed time scales with GFXCLK,
  including memory stalls. The 1,875 MHz target is hypothetical.
- Only 4,992 of 3,188,402 dispatches contain any sample. **2,109 cases
  contain none**. `observations` counts samples inside [start, end).
  `sampled_dispatches` and `sampled5_dispatches` count intervals with
  at least one and at least five samples across all runs. `time_fraction_hit`
  is the share of elapsed dispatch time in intervals containing any sample.
  `median_offset_ns` measures distance from midpoint to the nearest sample.
  `max_endpoint_gap_ns` is the largest sample spacing bracketing a dispatch
  endpoint. `nearest_sample_cycles` uses only the closest midpoint reading
  to show sensitivity to interpolation.
- `raw_mad_pct` and `normalized_mad_pct` are the median absolute deviations
  of the seven run totals in ns and estimated cycles, respectively, expressed
  as a percentage of the corresponding median run total.

## Object and instruction audit

The 43 `kernels_gfx950.hsaco` files live beside their gfx942 counterparts
under [amd/benchmarks](../../../amd/benchmarks). They are **rebuilds**.
The collection contains no measured object hashes to establish binary
identity. The [kernel report](kernels.tsv) matches 80 timed signatures to
demangled LLVM labels, checks observed group sizes against the ELF limits,
and lists SHA-256 digests, mangled symbols, argument sizes, raw profiler
resources and AMDHSA metadata. The `unequal_fields` column compares counts
literally. Every timed symbol differs in at least one field. In these files,
profiler VGPR counts equal `4 * max(1, ceil(metadata VGPR / 8))`, SGPR counts
equal metadata rounded up to 16, and LDS bytes equal fixed group bytes
rounded up to 512. These are empirical relationships only. The report
preserves both sets of values without inferring register allocation or
occupancy.

The [ISA report](isa.tsv) covers 143,330 static instructions within the
80 timed ELF symbol ranges. It excludes alignment padding, warmers and
unused kernels, with each symbol counted once regardless of workload
repetitions. LLVM identifies 229 mnemonics. The [CDNA4 model](../../../docs/mi355x.md)
decodes the complete set, including `v_bitop3_b16` (56 occurrences in AES)
and `v_cvt_pk_f16_f32` (3 in FP16 throughput). The 27 remaining spelling
differences include encoding suffixes, carry instruction names, fused
multiply-add aliases and the legacy unsigned halfword multiply-add. The
probe checks instruction length and decoded name at each LLVM boundary.
Run `go test ./gpu_perf_scripts/calibration/mi355x` from the repository
root to walk the checked-in symbols with the simulator decoder. Neither
test alone establishes operand semantics or timing accuracy.

## Reproduction

Use Python 3.10+ with NumPy, Go as specified in `go.mod` and Docker with
Linux amd64 support. The script pins the ROCm 7.2.4 container by digest.
The optional source checkout needs the v1.3.2 commit locally. The builder
archives that revision into temporary storage, invokes the upstream HIP
Makefiles with `--offload-arch=gfx950 -fuse-cuid=none --genco`, then
unbundles the device ELF. Only temporary files are mounted in the container.

```sh
cd gpu_perf_scripts/calibration/mi355x
python3 -m unittest -v test_mi355x
python3 kernels.py                              # check both reports from checked-in objects
python3 kernels.py --source "$GPU_BENCHMARKS"   # also compare rebuilt bytes
```

Append `--update` to write reports and, when rebuilding, the objects.
The original private collection is only needed to regenerate the reference.
Its root contains `<benchmark>/collection/{collection.json,plan.json,runs.jsonl,dispatch/}`
and `clock_samples/<benchmark>/*.csv.gz`. To compare a fresh reduction
without changing the fixture, run the following from this directory.

```sh
tmp=$(mktemp)
python3 build_reference.py "$COLLECTION_ROOT" --output "$tmp"
diff <(gzip -dc reference.json.gz) <(gzip -dc "$tmp")
```

Omit `--output` to replace `reference.json.gz`. Raw profiler CSVs, clock
streams, machine identifiers, absolute timestamps and logs stay private.

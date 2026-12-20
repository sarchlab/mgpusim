# MI300X instruction and scalar diagnostics

Each sample issues a single dispatch of a hand-written gfx942 kernel. Run
from the MGPUSim root with `-timing -verify -report-kernel-dispatches`.
The examples use the default MI300X device.

| Sample | Example arguments | What changes across a series |
|---|---|---|
| `instruction_fetch_interference` | `-interferer-state=cold -num-waves=4 -probe-iterations=64` | Trips around a short probe loop |
| `scalar_atomic_service` | `-operation=dec -num-blocks=1152 -sectors=4 -start-sector=2 -spacing-sectors=1 -spread=1 -iterations=8` | Operations, each followed by a wait |
| `scalar_polling` | `-init=store -num-blocks=32 -sectors=2 -iterations=8` | Coherent scalar loads, each followed by a wait |
| `mfma_issue` | `-dtype=fp8 -num-waves=4 -chains=4 -instructions=1024` | MFMA instructions per wave |

For example, compare the two fetch conditions at the same probe length.

```sh
for state in hot cold; do
  go run ./amd/samples/instruction_fetch_interference -timing -verify \
    -report-kernel-dispatches -metric-file-name="fetch-$state" \
    -interferer-state="$state" -num-waves=4 -probe-iterations=64
done
```

**Fetch interference.** Wave 0 traverses the measured chain or a separate
copy as a conditioner. The probe waves each execute one warm-up iteration.
After a barrier, wave 0 traverses the same 16 targets in both cases while
the others run the requested number of probe iterations. Check the per-wave
tags and visit counts. Compare durations against the zero-iteration controls
at fixed wave count. The entire dispatch includes conditioning. A curve alone
cannot establish cache residency or a physical response ordering structure.

**Scalar service and polling.** Each workgroup has one wave. Groups of
16 waves cycle through 64-byte sectors. They share a word or use consecutive
words in each sector. Compare a scalar decrement, a scalar load and a
single-lane vector atomic addition of −1. The address check covers every
wave. Decrements can complete in any order, so check their returned sums per
address together with every final word. In the polling experiment the
initializing store or decrement uses a private word per wave. The clean
case performs no GPU-side update. The store changes the host seed by one
to make a missing write observable.

**Matrix issue.** All input elements are one. Each MFMA adds 16 (FP16 or
BF16) or 32 (FP8) to each of its FP32 accumulator elements. Compare one
dependent chain with four interleaved chains at fixed wave count. Fit
dispatch duration against instruction count for each series. The slope
includes loop and scheduling overhead, and several waves can compete for
the same issue resources.

See the [release calibration guide](../../../../gpu_perf_scripts/calibration/release/README.md#gfx942-diagnostics)
for the hardware collection, source pin and object checks.

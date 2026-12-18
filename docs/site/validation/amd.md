---
title: AMD calibration
description: Read the MI300X release report and check which MI355X timings have hardware references.
---

Open the [MGPUSim calibration report](https://sarchlab-calibration-report.netlify.app/?project=mgpusim) and select a run and device. The [release workflow](https://github.com/sarchlab/mgpusim/tree/main/gpu_perf_scripts/calibration/release) pairs simulated dispatches with recorded hardware timings.

## Interpret the homepage snapshot

The [MI300X v5.7.2 run](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2) was **still in progress** at 01:20 UTC on December 17, 2026. The snapshot uses **Program** view and the **Full benchmarks** group, which excludes Tier 1 microbenchmarks.

| Pairs | Median error | P90 error | Rank (ρ) |
| ---: | ---: | ---: | ---: |
| 1,108 | 9.61% | 31.1% | 0.9951 |

The rank column reports Spearman’s correlation. Each pair represents a complete configuration with both simulated and hardware kernel times. Long-running cases can appear later, so early snapshots can favor shorter workloads. The live report may show a different count.

## Investigate an outlier

In **Program** view, compare the sum of kernel durations for one input. Switch to **Kernel** view where available to check whether one slow dispatch dominates the error or errors cancel. Match the launch shape and order before comparing repeated calls.

For the main MI300X v1.2 reference, the hardware ran with a 1,680 MHz core clock cap. The reference uses median dispatch durations from seven runs recorded with `rocprofv3 --kernel-trace`. The [collection notes](https://github.com/sarchlab/mgpusim/tree/main/gpu_perf_scripts/calibration/release#reference-data) document the warmup and toolchain.

## MI355X coverage

The [MI355X reference](https://github.com/sarchlab/mgpusim/tree/main/gpu_perf_scripts/calibration/mi355x) covers 1,017 Tier 1 and 2,039 Tier 2 configurations. These are measurements from hardware. They do not count completed simulations. Compare against raw median dispatch durations first. Hardware clocks varied, while the model uses a fixed 1,875 MHz. The clock-normalized estimate helps diagnose sensitivity.

Timing remains preliminary. The [MI355X model notes](https://github.com/sarchlab/mgpusim/blob/main/docs/mi355x.md) list inherited MI300X assumptions, including scheduling, cache timing and launch costs. Check those assumptions before interpreting a cross-device speedup.

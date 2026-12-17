---
title: Read the calibration report
description: Compare simulated GPU kernel times with hardware measurements.
---

[Open the MGPUSim calibration report](https://sarchlab-calibration-report.netlify.app/?project=mgpusim) and select a run and device. Use the same input sizes, kernel variants and precision when comparing results.

## Choose the unit of comparison

- **Program** sums kernel times within a complete configuration. A workload with many dispatches contributes one observation per configuration.
- **Kernel** lets you examine individual dispatches where available. Check this view if a fast kernel and a slow kernel might cancel each other out.

These times exclude host orchestration. They cannot predict how long the simulator will take on your computer.

## Interpret the homepage snapshot

The homepage uses the Full benchmarks group in Program view. It excludes Tier 1 microbenchmarks. The paired count includes only configurations with both simulated and hardware results. Long-running workloads can appear later, so a partial snapshot can favor short cases.

Median error describes the middle observation. P90 describes the error at the 90th percentile. Spearman’s correlation measures agreement in ordering. A model can rank configurations well and still systematically underestimate their execution time.

## Reproduce a comparison

The [release workflow](https://github.com/sarchlab/mgpusim/tree/main/gpu_perf_scripts/calibration/release) pairs simulations with recorded hardware measurements. Review the [MI355X reference notes](https://github.com/sarchlab/mgpusim/tree/main/gpu_perf_scripts/calibration/mi355x) before comparing clocks or workloads across devices. A close timing match alone cannot identify the underlying hardware mechanism.

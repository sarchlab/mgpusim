---
title: Compare simulation with hardware
description: Match dispatches, choose an aggregation and check whether a timing result supports your claim.
---

First decide what you want to predict. A model can rank two designs correctly while underestimating both execution times. A close match on one input can also hide a poor prediction of how runtime scales.

## Choose the unit of comparison

| Question | Measurement |
| --- | --- |
| How long does one launch take? | Match individual dispatches by kernel, launch order, grid and block size. |
| How much kernel work does a configuration require? | Sum the same timed launches on each side. Check for opposing errors in the individual durations. |
| How much faster is the variant? | Divide baseline time by variant time separately on hardware and in simulation. |

A sum of kernel durations excludes host orchestration and can double-count overlapping work. For a latency study, measure the interval from the first start to the last completion. Keep [simulated time](../../experiments/results/) separate from the time the simulator runs on your computer.

## Read the distribution

The median describes the middle observation. The 90th percentile (P90) shows how large errors get toward the upper end. Spearman’s ρ measures agreement in rank. Check the underlying pairs for consistent overprediction or underprediction.

The [AMD release report](../amd/) and [NVIDIA calibration](../nvidia/) use different workloads and weighting. State the selection, metric and sample count alongside any summary.

## Reproduce a comparison

1. Record the simulator revision, device, clock, command, input size, precision and kernel variant. Keep the binary or trace.
2. Match warmup, launch sequence and measurement boundaries. Inspect unmatched launches before aggregating.
3. Check a second workload that was outside the calibration set. If you attribute a gain to fewer remote requests, [measure that traffic](../../experiments/workgroup-scheduling/) alongside kernel time.

Review the [model limitations](../limitations/) for the mechanism you plan to study.

---
title: How accurate is MGPUSim?
description: Compare simulated GPU time with hardware measurements for MI300X, MI355X and H100 PCIe.
---

Timing accuracy varies by workload. The two studies below use different inputs and weighting, so compare your workload with similar cases in the same study.

## AMD MI300X

**9.61% median error** across 1,108 paired application configurations in the [v5.7.2 report](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2). The 90th percentile was 31.1%. The model closely matched the hardware ranking (Spearman’s ρ = 0.9951).

This partial snapshot from December 17, 2026 uses **Program → Full benchmarks**. Each configuration contributes one pair of times, summed over its kernel launches. The live report includes later results.

## AMD MI355X

The [MI355X reference](https://github.com/sarchlab/mgpusim/tree/main/gpu_perf_scripts/calibration/mi355x#reading-the-reference) gives the median hardware time over seven runs for each kernel. Start with the measured times. Use the 1,875 MHz estimates to check how clock variation affects the comparison.

## NVIDIA H100 PCIe

**19.9% median error** in the [H100 study](https://github.com/sarchlab/gpu_benchmarks/pull/261) covering 922 configurations across 85 benchmarks. Each benchmark had equal weight. Large errors on workloads such as global atomics raised the mean to 60.2%. See [H100 timing assumptions](https://github.com/sarchlab/mgpusim/blob/main/docs/nvidia.md#timing-accuracy).

## Check your workload

For a kernel that takes **10 µs** on hardware, predictions of **8 µs** and **12.5 µs** both give **25% symmetric error**. Divide the absolute time difference by the smaller time.

Match the device, input and launch sequence. Compare [individual kernel times](../results/) as well as totals. One slow prediction can cancel out a fast one.

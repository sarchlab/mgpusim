---
title: NVIDIA calibration
description: Interpret the H100 PCIe timing comparison and check whether the same assumptions apply to your trace.
---

The [H100 PCIe study](https://github.com/sarchlab/gpu_benchmarks/pull/261) compared 922 selected configurations across 85 benchmarks in Tiers 1–5. It used raw Nsight Systems timings and gave each benchmark equal weight. The **median symmetric error was 19.9%** and the **mean was 60.2%**.

## Read the error metric

The [calibration study](https://github.com/sarchlab/mgpusim/pull/501) defines symmetric error as the absolute difference between the two times divided by the smaller time. A 10 µs hardware kernel simulated in either 5 µs or 20 µs has a 100% error. Large misses on a few workloads, including `altis_gups` with global atomics, raise the mean.

The study used a different workload mix and weighting from the [MI300X report](../amd/). Comparing the two median percentages directly would confound those differences with model accuracy.

## Check a new trace

1. [Collect the trace](../../nvidia/collection/) for the measured input and verify the application on hardware. The bundled Vector Add excerpt covers only two blocks.
2. Match the kernels in the timed region against [per-launch cycles](../../experiments/results/#nvidia-replay-results). The H100 model uses 1,755 MHz. Record the measured hardware clock and exclude the time spent tracing.
3. Inspect the [opcode mix](../../experiments/results/#inspect-the-instruction-mix). The matrix instructions `HMMA`, `HGMMA`, `DMMA` and Tensor Memory Accelerator (TMA) copies use one-cycle approximations. TMA copies generate no simulated memory traffic.

The Tier 5 results cover small, two-layer prefill workloads. Launch overhead can dominate them. They give little evidence for full-size models or token decoding.

## A100 scope

The [A100 preset](https://github.com/sarchlab/mgpusim/blob/main/nvidia/platform/platform.go) derives from H100 and changes clock frequency, SM count and L2 capacity. It has no separate hardware calibration. Treat it as experimental.

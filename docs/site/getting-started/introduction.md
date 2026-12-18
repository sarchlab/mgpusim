---
title: Get started with MGPUSim
description: Pick a research question, run a small GPU workload and find the source code that controls its timing.
---

MGPUSim lets you change a GPU design and measure what happens to a workload. For example, would a different placement of workgroups reduce the time spent fetching data from another GPU?

## Try a first run

[Install the tools and clone the repository](../installation/). Both examples run on your CPU.

- **[Run an AMD kernel](../amd/)** to execute a filter, check its output against a CPU reference and read the simulated kernel time.
- **[Replay an NVIDIA trace](../nvidia/)** to follow a recorded vector addition, count warp instructions and inspect per-kernel timing.

If you are starting from your own program, [choose a simulation model](../choosing/) first. It determines what you can change without preparing a new input.

## Test a design idea

Start with a hypothesis and a measurement that could disprove it.

| Question | Experiment |
| --- | --- |
| Can moving work reduce remote traffic? | [Change a scheduler in Go](../../experiments/workgroup-scheduling/) and compare two runs. |
| Why does a wave wait after a load returns? | [Vary the delay before the wait](../../amd/compute-unit/) and predict the next issue cycle. |
| Where do the cycles in a CUDA launch go? | [Follow a thread block](../../nvidia/overview/) from the trace to the SM. |
| Can I trust a speedup? | [Check the timing boundary and workload coverage](../../validation/methodology/). |

## Find a component

The [AMD guide](../../amd/overview/) starts with a Go program submitting commands. The [NVIDIA guide](../../nvidia/overview/) starts with a list of recorded launches. Both use [Akita](https://github.com/sarchlab/akita) to schedule events and exchange messages between simulated components.

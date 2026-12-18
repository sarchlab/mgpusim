---
title: Architecture map
description: Find the component that makes a scheduling, instruction issue or memory decision in each GPU model.
---

Start with the decision you want to change. **Which GPU runs a workgroup?** Look in the AMD driver. **Which warp issues next?** Look in the NVIDIA SM sub-partition. Follow a decision into the implementation below.

| Decision | [AMD system](../amd/overview/) | [NVIDIA system](../nvidia/overview/) |
| --- | --- | --- |
| What work enters the model? | [Go host and runtime](../amd/runtime/) | [Recorded SASS](../nvidia/traces/) |
| When does a kernel launch? | [Command queues](../amd/driver/) | [Trace driver](../nvidia/driver/) |
| Where does a group of threads run? | [Workgroup dispatch](../amd/command-processor/) | [Thread block dispatch](../nvidia/dispatch/) |
| Which instruction can issue? | [Wavefronts on a CU](../amd/compute-unit/) | [Warps on an SM sub-partition](../nvidia/smsp/) |
| Where does a load spend time? | [Vector memory path](../amd/memory-hierarchy/) | [SM caches and HBM](../nvidia/memory/) |
| Where are parameters set? | [Device builder](../amd/device-configuration/) | [Platform presets](../nvidia/configuration/) |

## A question both models can answer

**Would a larger L2 reduce kernel time?** Start with a fixed workload. Record its time and inspect where loads stall. Change only the modeled L2 capacity and repeat. A lower miss count can leave kernel time unchanged when other work hides the latency.

On MI300X, capacity is specified per compute die. On H100, follow the near and home banks before interpreting a hit. Equal total capacities can give a single thread block access to different amounts of data.

## What the implementations share

Both models use Akita’s event engine, messaging and memory components. They implement dispatch and instruction scheduling separately. A change to [AMD dispatch](https://github.com/sarchlab/mgpusim/tree/main/amd/timing/cp) stays on that path. A change to Akita’s write-back cache can affect both models.

To try an end-to-end change, [place workgroups closer to their data](../experiments/workgroup-scheduling/) on two simulated GPUs.

---
title: Choose a simulation model
description: Decide which input you need and which parts of execution can change during a simulation.
---

**Will your design change what the program does?** A faster cache might only change when a load completes. A different synchronization policy might also change which branch a thread takes. The distinction matters when you choose an input.

## Execute a binary on AMD

A Go host allocates memory, prepares inputs and launches a compiled GPU kernel. The simulator computes register values and addresses as it executes. Change the input to a data-dependent kernel and it can follow a different path.

Use **functional emulation** to check output or **timing simulation** to study the hardware. A new HIP workload needs a compatible kernel binary and host logic. The [FIR example](../amd/) includes both.

## Replay a trace on NVIDIA

The simulator reads the SASS instructions and memory addresses that each warp executed. Changing the modeled cache can change timing while the recorded instruction stream stays fixed. If your experiment changes the input, control flow or addresses, [record another trace](../../nvidia/collection/).

Replay estimates timing. To check numerical results, verify the original application during collection. The [Vector Add example](../nvidia/) includes a short trace.

## Select a device

| Model | Command option | Scope |
| --- | --- | --- |
| AMD MI300X | `-gpu=mi300x` | Default AMD model, CDNA3 (gfx942) |
| AMD MI355X | `-gpu=mi355x` | CDNA4 (gfx950), selected workloads |
| NVIDIA H100 PCIe | `-device H100` | Default NVIDIA model, Hopper |
| NVIDIA A100 | `-device A100` | Experimental, uncalibrated |
| AMD R9 Nano | `-gpu=r9nano` | Deprecated, GCN3 (gfx803) |

AMD samples infer the instruction set from the GPU. Use an explicit `-arch` override only if you intend to mix targets. A device flag cannot recompile a kernel or turn a recorded trace into one from a different GPU.

## MI355X

The [Instinct models](../../amd/instinct/) share a builder. MI355X changes the compute unit count, local data share and HBM configuration. Some timing assumptions still come from MI300X. Check the [validation scope](../../validation/amd/) before comparing results.

## Other platforms

The experimental [wafer-scale platform](https://github.com/sarchlab/mgpusim/tree/main/amd/samples/runner/timingconfig/waferscale) connects R9 Nano based tiles.

[Browse workloads](../../workloads/overview/) · [Compare modeling limits](../../validation/limitations/)

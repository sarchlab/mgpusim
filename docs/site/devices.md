---
title: GPU models
description: Choose a device model and a matching instruction set.
---

For AMD timing simulation specify a platform, an instruction set and a compatible kernel. The explicit pairs below work independently of the default target.

| Model | Flags | Kernel target |
| --- | --- | --- |
| MI300X | `-gpu=mi300x -arch=cdna3` | gfx942 |
| MI355X | `-gpu=mi355x -arch=cdna4` | gfx950 |
| R9 Nano | `-gpu=r9nano -arch=gcn3` | gfx803 |

The MI300X model is the starting point for the examples. Some legacy programs embed a single GCN3 binary. Passing a different architecture flag cannot recompile it.

[Explore the MI300X and MI355X timing models](../instinct/) and see which workgroups share an L2 cache.

## MI355X

The initial CDNA4 model targets a subset of Tier 1 and Tier 2. Many timing assumptions come from MI300X. Read the [model notes](https://github.com/sarchlab/mgpusim/blob/main/docs/mi355x.md) before interpreting results.

## Other platforms

A [wafer-scale platform](https://github.com/sarchlab/mgpusim/tree/main/amd/samples/runner/timingconfig/waferscale) connects R9 Nano based tiles. The experimental [NVIDIA simulator](https://github.com/sarchlab/mgpusim/tree/main/nvidia) uses SASS traces and a separate command. It has not been validated against hardware.

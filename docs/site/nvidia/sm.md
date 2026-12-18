---
title: Streaming multiprocessor
description: Follow a block as the SM assigns warps, releases a barrier, and reports completion.
---

**What stays together when a block runs?** A streaming multiprocessor (SM) hosts all warps of a block. It distributes them across SM sub-partitions (SMSPs), each with its own [warp scheduler](../smsp/). They share one L1 cache and one set of [shared-memory banks](../memory/).

## Place eight warps

After the [GPU controller](../dispatch/) sends a block, the SM admits it and queues its warps. The [SM controller](https://github.com/sarchlab/mgpusim/blob/main/nvidia/sm/smcontroller.go) assigns waiting warps round-robin and sends a list to each sub-partition that receives work.

For the first Vector Add block on an idle SM, the four sub-partitions receive the following lists.

| SMSP | Warp IDs |
| --- | --- |
| 0 | 0, 4 |
| 1 | 1, 5 |
| 2 | 2, 6 |
| 3 | 3, 7 |

The SM keeps its position in the rotation between batches. Assignment determines which warps compete for a scheduler. Each scheduler then chooses which instruction to issue.

## Release a block barrier

Consider a different block with three warps. Two reach `BAR.SYNC` while the third is still running. The waiting warps stop issuing. If the third warp exits, the SM now counts two live warps and two arrivals. It sends a release to all sub-partitions, allowing the waiting warps in this block to resume.

The model counts arrivals per block. It treats `BAR.SYNC` and `BAR.RED` as barriers for all live warps. When the last warp finishes, the SM reports the block's original thread allocation back to the GPU.

## Change the model

For warp placement, edit `dispatchWarpsToSMSPs`. For synchronization, follow `processBarrierArrive` and `tryReleaseBarrier` in the same controller. The [barrier tests](https://github.com/sarchlab/mgpusim/blob/main/nvidia/runner/sharedmem_barrier_test.go) exercise interactions between warps on different sub-partitions.

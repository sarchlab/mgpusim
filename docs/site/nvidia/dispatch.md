---
title: Thread block dispatch
description: See which streaming multiprocessor receives the next block and when the GPU can dispatch more work.
---

**Which streaming multiprocessor gets the next thread block?** The [GPU controller](https://github.com/sarchlab/mgpusim/blob/main/nvidia/gpu/gpucontroller.go) takes blocks in trace order and chooses among streaming multiprocessors (SMs) that have room. The code also calls a block a cooperative thread array (CTA).

## Choose an SM

For the next block, `pickSM` checks two limits. Each recorded warp occupies 32 thread slots, even if only some lanes are active. Each block occupies one CTA slot. Among eligible SMs, the controller prefers the fewest assigned blocks, then the fewest assigned threads. A tie goes to the first candidate in a scan starting at the previous selection.

For example, take a block with eight warps. It needs 256 thread slots. Both presets allow 2,048 threads and 16 blocks per SM.

| SM | Blocks | Threads | Result |
| --- | ---: | ---: | --- |
| 0 | 8 | 2,048 | No thread slots remain |
| 1 | 4 | 1,024 | Fits, busier than SM 2 |
| 2 | 3 | 768 | Receives the block |

This placement rule does not account for per-block register or shared-memory consumption. Check that limitation before using it to study occupancy.

## Control the dispatch rate

The H100 preset can send up to eight blocks in a batch (`CWDIssueWidth`), then waits seven cycles (`GPU2SMThreadBlockAllocationLatency`). A full output port or a lack of SM capacity can cut a batch short. Once the [SM](../sm/) reports a completed block, the controller frees its slots.

To test a placement policy, change `pickSM` while holding the [dispatch settings](../configuration/) fixed. Use a trace with enough blocks to revisit busy SMs. The bundled two-block excerpt leaves most SMs idle.

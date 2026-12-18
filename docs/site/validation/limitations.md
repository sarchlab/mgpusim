---
title: Model limitations
description: Check the evidence behind a prediction before extending it to new hardware, kernels or workloads.
---

A timing match alone cannot identify the mechanism that produced it. For example, a short memory latency can hide a slow scheduler. Check that the model represents the behavior your experiment depends on.

## What does the run establish?

| Observation | What to check next |
| --- | --- |
| AMD FIR printed `Passed!` | The output matched its CPU reference. Check [hardware timings](../amd/) separately. |
| NVIDIA replay completed | Check [trace coverage](../../nvidia/traces/) and verify numerical results in the original CUDA program. |
| A scheduling change reduced kernel time | Compare the predicted change in requests, queueing or concurrency with [recorded events](../../experiments/daisen/). |
| A model ranks inputs correctly | Inspect absolute errors and test the predicted speedup on a new input. |

## Where can a prediction fail?

**AMD.** MI355X inherits timing parameters from MI300X. Check the [device assumptions](../amd/#mi355x-coverage) when studying a change to the scheduler, caches or launch path. A successful run of one kernel only exercises the instructions used by that binary and input.

**NVIDIA.** Replay fixes the instruction stream and addresses. If a new policy could change branches or dynamic work assignments, the [original trace](../../nvidia/overview/) may no longer represent that execution. Instruction caches and contention among global atomics are outside the current model. Check [tensor and TMA approximations](../nvidia/#check-a-new-trace) for inference kernels.

## Test the explanation

For the [workgroup placement experiment](../../experiments/workgroup-scheduling/), change the page layout after testing both policies. Predict which groups will use remote memory, then compare request counts and time again. If the time improves while traffic stays flat, investigate another cause before crediting locality.

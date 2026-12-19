---
title: Memory hierarchy
description: Trace global loads through L1, L2, and DRAM, and see why shared-memory bank conflicts follow a different path.
---

**How many requests does one warp load generate?** For a global load (`LDG`) or store (`STG`), the [address logic](https://github.com/sarchlab/mgpusim/blob/main/nvidia/trace/global.go) groups the active lanes' addresses by 128-byte cache line. Each request spans the first through last 32-byte sector touched in that line.

## Vary the stride

Suppose 32 lanes each read four bytes starting at a line boundary. Change the distance between consecutive lanes' addresses.

| Stride | Cache lines | Earliest time to send all requests |
| --- | ---: | ---: |
| 4 bytes, as in [Vector Add](../traces/) | 1 | 1 cycle |
| 8 bytes | 2 | 2 cycles |
| 128 bytes | 32 | 32 cycles |

Each [SMSP](../smsp/) sends at most one line request per cycle. A busy port can delay sends. The load completes only after all replies arrive, so the table gives a lower bound on send time alone.

## Follow an H100 cache miss

[Select a near bank on the GPU map](../gpu/) to see its home banks and DRAM channel.

1. The four sub-partitions of an SM share one [L1 data cache](https://github.com/sarchlab/mgpusim/blob/main/nvidia/sm/builder.go). The SMSP [hashes the line address](https://github.com/sarchlab/mgpusim/blob/main/nvidia/smsp/smspcontroller.go) before sending the request.
2. An L1 miss goes to a nearby L2 bank in the SM's partition. Each of two partitions has ten near banks that hold copies of lines used by its SMs.
3. A near miss goes to one of 20 home banks. A home miss reaches one of ten DRAM controllers. The [GPU builder](https://github.com/sarchlab/mgpusim/blob/main/nvidia/gpu/builder.go) separates travel delay from time spent occupying the L2 bank, so requests can overlap.

## Other memory instructions

Shared loads and stores use [32 banks on the SM](https://github.com/sarchlab/mgpusim/blob/main/nvidia/trace/shared.go). Consecutive four-byte words use different banks. A 128-byte stride sends all 32 lanes to distinct words in one bank, forcing extra service rounds. Lanes reading the same word can share a read.

Local loads and stores use a fixed latency without L2 traffic. The model omits global atomic contention and memory traffic from Tensor Memory Accelerator (TMA) copies. Check the [timing assumptions](https://github.com/sarchlab/mgpusim/blob/main/docs/nvidia.md#timing-accuracy) for workloads that rely on these operations.

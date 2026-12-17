---
title: How MGPUSim runs a kernel
description: Follow a kernel from the host program to the compute units.
---

MGPUSim uses Akita's discrete-event engine. A host program picks one of two platforms. **Functional emulation** executes instructions to produce results. **Timing simulation** also models the hardware resources that determine when those results become available.

## Follow a dispatch

1. A Go benchmark prepares data and loads the kernel code object. The [runtime](https://github.com/sarchlab/mgpusim/tree/main/amd/runtime) owns allocations, queues and host commands.
2. The [driver](https://github.com/sarchlab/mgpusim/tree/main/amd/driver) processes commands and communicates with the simulated GPUs. The command processor dispatches workgroups to compute units.
3. A [timing compute unit](https://github.com/sarchlab/mgpusim/tree/main/amd/timing/cu) schedules wavefronts and models pipelines. It reuses instruction semantics from the [emulator](https://github.com/sarchlab/mgpusim/tree/main/amd/emu). A separate emulation run is unnecessary.
4. Once the work completes, a benchmark can read back the results and check them. The timing reporter records metrics in SQLite.

## Choose a starting point for a hardware change

| Question | Model notes |
| --- | --- |
| Which wave can issue next? | [MI300X instruction issue](https://github.com/sarchlab/mgpusim/blob/main/docs/mi300x-cu-issue.md) |
| How are lane accesses combined? | [Vector memory](https://github.com/sarchlab/mgpusim/blob/main/docs/mi300x-vector-memory.md) |
| Which L2 slice handles a request? | [Address mapping](https://github.com/sarchlab/mgpusim/blob/main/docs/mi300x-l2-folding.md) |
| How are atomic operations ordered? | [Global atomics](https://github.com/sarchlab/mgpusim/blob/main/docs/mi300x-atomics.md) |
| When does data move between GPUs? | [Page migration](https://github.com/sarchlab/mgpusim/blob/main/docs/page-migration.md) |

Keep device parameters in [timing configuration](https://github.com/sarchlab/mgpusim/tree/main/amd/samples/runner/timingconfig). When changing components, follow the [Akita architecture rules](https://github.com/sarchlab/akita/blob/main/doc/architecture.md).

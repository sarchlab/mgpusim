---
title: SM sub-partition
description: See how an SM sub-partition selects a warp, checks register dependencies, and assigns an execution pipeline.
---

**Why can a warp stall even when the scheduler has an issue slot?** Each SM sub-partition (SMSP) can issue one warp instruction per cycle. The [scheduler](https://github.com/sarchlab/mgpusim/blob/main/nvidia/smsp/scheduler.go) scans its resident warps in arrival order and takes the first eligible instruction. Each warp must issue its own instructions in trace order.

## Follow a dependent add

The first warp in the [Vector Add trace](../traces/) contains this sequence, shown with only the relevant registers.

| Program counter | Operation | Dependency |
| --- | --- | --- |
| `00a0` | `LDG.E` writes R4 | Waits for the address in R4 |
| `00b0` | `LDG.E` writes R3 | Uses the address in R2 |
| `00c0` | `IMAD.WIDE` writes R6 | Can proceed while the loads are outstanding |
| `00d0` | `FADD` reads R4 and R3 | Waits for both loads |

The [scoreboard](https://github.com/sarchlab/mgpusim/blob/main/nvidia/smsp/scoreboard.go) tracks pending register reads and writes within a warp. A load keeps its destination busy until all [memory requests](../memory/) for that instruction return. The scheduler can select another warp in the meantime. An unavailable execution unit, a [block barrier](../sm/), or an earlier shared store before a shared load can also prevent issue.

## Inspect pipeline choices

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd -opcode-mix mix.json
```

The [opcode report](https://github.com/sarchlab/mgpusim/blob/main/nvidia/runner/opcodemix.go) counts dynamic warp instructions across all launches. For each opcode, `match` records how the model chose a pipeline. It checks an `exact` entry, a `family` rule, a `similar` spelling, then the `default` fallback. Inspect frequent fallbacks before trusting the timing. Even an exact match only identifies the selected template.

For a scheduling experiment, change `issueWarps` or `nextIssueIndex`. For instruction timing, inspect [`PipelineTable` and `IssueInterval`](https://github.com/sarchlab/mgpusim/blob/main/nvidia/smsp/stage.go). The first describes the stages an instruction traverses. The second controls how soon its execution unit can accept another instruction.

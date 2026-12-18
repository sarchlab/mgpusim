---
title: Microbenchmarks
description: Use a pointer chase to measure the cost of dependent loads on MI300X and identify the corresponding launches in an H100 trace.
---

A pointer chase uses the result of each load as the address of the next. This makes it useful for studying latency. To study throughput with many requests in flight, try the [global memory concurrency sample](https://github.com/sarchlab/mgpusim/tree/main/amd/samples/global_memory_concurrency) instead.

## Vary the working set on MI300X

Run this [Tier 1 sample](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/microbench/cachelatencyvector) from the MGPUSim root. It uses one active lane, a shuffled chain with nodes spaced 64 bytes apart and a fixed number of measured loads.

```sh
go run ./amd/samples/pointer_chasing_vector -gpu=mi300x \
  -array-bytes=4096 -active-lanes=1 -num-accesses=4097 \
  -timing -verify -report-kernel-dispatches -metric-file-name=chase4k
```

The first launch walks the chain to prime the caches. The second repeats the chase from the same node. Both use the same kernel name, so select the **second launch** by start time.

```sh
sqlite3 -readonly -header -column chase4k.sqlite3 "
  SELECT (EndPS - StartPS) / 1000.0 / 4097 AS ns_per_step
  FROM mgpusim_kernel_dispatches
  ORDER BY StartPS, TaskID LIMIT 1 OFFSET 1;"
```

Repeat with `-array-bytes=65536` and `-metric-file-name=chase64k`. Query `chase64k.sqlite3` with the same divisor. The average includes loop overhead and a share of the dispatch cost. A change in this average alone cannot identify which cache served the loads.

## Find the measured launch on H100

The [CUDA pointer chase](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier1/pointer_chasing_vector/cuda) names the primer and measured kernel separately. [Collect a trace](../../nvidia/collection/) and keep the primer in the replay. Use `-kernel-times chase.json` to find the entry containing `vector_pointer_chase_kernel`. Divide its `cycles` by the CUDA run's `num_accesses` to get cycles per step. Check the lane count too. CUDA defaults to 32 active lanes, while the MI300X example uses one.

---
title: Your first architecture experiment
description: Reduce remote memory requests by changing how a Unified GPU assigns Vector Add workgroups.
---

**Schedule workgroups across two GPUs.** Can you reduce cross-GPU traffic without changing the kernel or moving data?
Try assigning even workgroups to one GPU and odd workgroups to the other.

## Run the experiment

From the MGPUSim repository root, with the [installation prerequisites](../installation/) including Python 3, run:

```sh
python3 docs/site/examples/workgroups.py
```

The script builds Vector Add twice, checks both outputs against a CPU reference,
and prints the simulated kernel time and outgoing RDMA request count.
Go's `-overlay` flag applies the edits to temporary builds. Your checkout stays unchanged.

## Follow the data

Two modeled MI300X GPUs appear as **one logical GPU** with `-unified-gpus=1,2`.
One kernel adds two arrays of 8,192 floats. Each of eight workgroups handles
1,024 floats, exactly one 4 KiB page per array. The allocator alternates pages
between the GPUs. Each array spans eight pages, so all three start on the same GPU.

| IDs | Data | Contiguous | Interleaved |
| --- | --- | --- | --- |
| 0, 2 | GPU 1 | GPU 1 | GPU 1 |
| 1, 3 | GPU 2 | **GPU 1** | GPU 2 |
| 4, 6 | GPU 1 | **GPU 2** | GPU 1 |
| 5, 7 | GPU 2 | GPU 2 | GPU 2 |

With contiguous scheduling, workgroup 1 runs on GPU 1 but reads both inputs
and writes its output on GPU 2. Can you predict which three other workgroups
also access remote pages?

## Set up a fair comparison

The [example script](https://github.com/sarchlab/mgpusim/blob/main/docs/site/examples/workgroups.py)
makes three changes common to both builds.

- In `amd/samples/sample/setup.go`, set `Log2PageSize = 12` for 4 KiB pages.
  The MI300X timing model normally uses 2 MiB pages.
- In `amd/benchmarks/amdappsdk/vectoradd/vectoradd.go`, use 1,024 threads
  instead of 64 in both the launch and its kernel arguments.
- In `amd/driver/driver.go`, split the grid evenly. The default CU-based
  partition gives all eight groups to the first GPU on this small grid.

Both builds use `-magic-memory-copy` to exclude host copy timing.
The contiguous run is a controlled baseline, not the stock configuration.

## Change the workgroup mapping

In `amd/kernels/gridbuilder.go`, find `NextWG`. After the builder selects
a slot and before it calls `b.spawnWorkItems(wg)`, the second build
changes the logical workgroup ID. Here is the mapping for this two-GPU grid:

```go
first := int(b.selection.First)
slot := wg.IDX - first
member := first / 4
wg.IDX = 2*slot + member
```

GPU 1 starts at slot 0 and gets IDs 0, 2, 4, 6. GPU 2 starts at slot 4
and gets IDs 1, 3, 5, 7. Each ID appears exactly once. The grid cursor still
advances normally. The script guards this mapping so it only runs on the
expected one-dimensional grid and partitions.

## Compare results

Both runs passed verification in this example.

| Policy | Outgoing RDMA requests | Driver kernel time |
| --- | ---: | ---: |
| Contiguous | 384 | 7.383 µs |
| Interleaved | 0 | 4.034 µs |

Sum `outgoing_trans_count` across the two RDMA engines. Adding incoming
counts would count the same requests twice. Use the Driver's `kernel_time`
for the whole launch, since the two GPUs execute concurrently.

The interleaved run took **45% less simulated time** here. The mapping works
because the pages alternate at exactly the same granularity as the workgroups.
With a different data layout, the same policy could increase traffic.

For a quick check, change the last line of the mapping in the script to
`wg.IDX = 2*slot + (1-member)`. Both GPUs still get four groups.
Predict the RDMA count before you rerun the script.

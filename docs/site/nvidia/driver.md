---
title: Replay driver
description: See when a kernel starts and finishes, which delays appear in the totals, and how the driver owns active traces.
---

**Why does the command report more cycles than the kernels add up to?** The driver waits before launching work. The command counts that time, while each kernel's timer starts when the driver sends the launch to the GPU.

## Follow a launch

1. The [runner](https://github.com/sarchlab/mgpusim/blob/main/nvidia/runner/runner.go) loads the [trace directory](../traces/) and builds a platform with one GPU. It queues the recorded kernels in file order through `Driver.RunKernel` before starting the simulation.
2. When the device is free, the [driver](https://github.com/sarchlab/mgpusim/blob/main/nvidia/driver/driver.go) counts down `LaunchOverheadLatency`. Both presets use 2,000 cycles, including before the first launch. The driver sends the kernel ID and records the start time.
3. The [GPU controller](../dispatch/) reports completion after the last block finishes. When the driver receives the message, it records the end time and makes the device available again.

Launches run one at a time even when the trace header contains CUDA stream IDs. Caches can stay warm between launches in the same run. Host memory copies and CPU execution contribute no modeled time.

## Interpret the JSON

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd -kernel-times times.json
```

In the [per-launch records](https://github.com/sarchlab/mgpusim/blob/main/nvidia/runner/kerneltimes.go), `index` starts at zero and counts launches, skipping copy rows. Use it with `name` to distinguish repeated launches of the same kernel.

- `cycles` equals `end_cycle - start_cycle`. Use it for [per-kernel hardware comparisons](../../getting-started/accuracy/#nvidia-h100-pcie).
- The last `end_cycle` gives the command's total simulated cycles. It includes the initial wait and any gaps between launches. [Try changing the delay](../configuration/) to see the difference.

## Change how launches work

For queue selection, start in `dispatchKernelsToDevices`. Each queued ID refers to an isolated copy in the shared [trace store](https://github.com/sarchlab/mgpusim/blob/main/nvidia/trace/store.go). The driver releases that copy on completion. Keep launch IDs distinct even if two entries refer to identical instructions.

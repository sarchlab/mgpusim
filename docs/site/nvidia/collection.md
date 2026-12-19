---
title: Trace collection
description: Collect a CUDA trace with Accel-Sim and measure the same workload separately with Nsight Compute.
---

**Run the CUDA program on the GPU that you want to study.** The [collector](https://github.com/sarchlab/mgpusim/tree/main/nvidia/tracecollector) uses Accel-Sim's NVBit tracer to record each warp's instructions. By default, it runs the program a second time under Nsight Compute (`ncu`) to measure hardware cycles and duration. Keep the binary, input, and random seed the same across runs.

## Collect a small ATAX trace

Use a Linux GPU machine with Go, CUDA, `make`, `xz`, and the [Accel-Sim tracer and post-processor](https://github.com/sarchlab/mgpusim/blob/main/docs/nvidia.md#3-get-the-accel-sim-nvbit-tracer-once-per-server). These commands assume the tools are under `~/accel-sim-framework`. Run them from the MGPUSim repository root.

```sh
export TRACER_TOOL=~/accel-sim-framework/util/tracer_nvbit/tracer_tool/tracer_tool.so
export TRACE_PROCESSOR=~/accel-sim-framework/util/tracer_nvbit/tracer_tool/traces-processing/post-traces-processing

make -C nvidia/benchmarks bin/polybench-atax
./nvidia/benchmarks/bin/polybench-atax -x 256 -y 256
```

The default build targets H100. For A100, add `ARCH=sm_80` to the build command. If you change targets, add `-B` to force a rebuild. Check that the native run prints `Passed!` before tracing.

```sh
go run ./nvidia/tracecollector -out nvidia/traces/atax-256 -- \
  nvidia/benchmarks/bin/polybench-atax -x 256 -y 256
```

Choose a new or empty directory for `-out`. To trace your own CUDA executable, replace everything after `--` with its command and arguments. Use a single CUDA context. The collector rejects multiple raw kernel lists.

## Check the two reports

- **Trace Info** should report two kernel launches for [ATAX](https://github.com/sarchlab/mgpusim/blob/main/nvidia/benchmarks/polybench/atax/atax.cu). Copy the [processed files](../traces/) to any machine with Go for replay.
- **Profile Info** reports the hardware measurements saved in `profile.txt` and `profile_ncu.csv`. If profiling is unavailable, a successful trace still works. Use `-trace-only` to skip profiling or `-profile-only` with the same arguments and output directory to add measurements later.

```sh
go run ./nvidia -trace-dir nvidia/traces/atax-256 -kernel-times atax-times.json
```

Compare [individual launch durations](../driver/) with the [hardware measurements](../../getting-started/accuracy/#nvidia-h100-pcie). The time spent recording instructions includes tracer overhead.

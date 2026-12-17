---
title: Design an experiment
description: Change workgroup size while holding the FIR input fixed.
---

## Compare two workgroup sizes

From the repository root, build FIR once and vary only the workgroup size. The input length and number of filter taps stay constant.

```sh
go build -o fir-sim ./amd/samples/fir
for n in 64 256; do
  ./fir-sim -timing -verify -disable-rtm -gpu=mi300x -arch=cdna3 \
    -length=4096 -taps=16 -block-size="$n" -metric-file-name="fir-$n"
  sqlite3 -header -column "fir-$n.sqlite3" "
    SELECT $n AS threads, round(Value * 1e6, 3) AS time_us
    FROM mgpusim_metrics
    WHERE What = 'kernel_time' AND Location = 'GPU[1].CommandProcessor';"
done
```

Both configurations should pass verification. A workgroup of 64 threads holds one wavefront on this target, while a group of 256 holds four. Grouping changes how work can be placed across compute units. If timing differs, repeat at a larger problem size to test whether the trend persists.

## Write a host program

Start with [the FIR host](https://github.com/sarchlab/mgpusim/blob/main/amd/samples/fir/fir.go). Its setup builds a platform and creates a runner. The benchmark owns its inputs, dispatches and checks. Change the benchmark for a new workload, or the platform builder for a new hardware design.

Read [Runtime and benchmark steps](https://github.com/sarchlab/mgpusim/blob/main/docs/runtime-and-benchmark-steps.md) before adding commands or changing the lifetime of host buffers. For new CDNA3 kernels use the [gfx942 build guide](https://github.com/sarchlab/mgpusim/blob/main/docs/gfx942-kernel-build.md).

Next, [change how a Unified GPU schedules workgroups](../workgroup-scheduling/) and measure cross-GPU traffic.

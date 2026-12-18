---
title: Install and run MGPUSim
description: Clone MGPUSim and run a bundled AMD kernel or NVIDIA trace on your CPU.
tableOfContents: false
---

On macOS or Linux, install [Go 1.27 or later](https://go.dev/doc/install) and [Git](https://git-scm.com/downloads). Both examples run on your CPU without a GPU, ROCm or CUDA.

```sh wrap
git clone https://github.com/sarchlab/mgpusim.git
cd mgpusim
```

Choose either example. Go downloads dependencies and builds the simulator on the first run.

## AMD · FIR filter

```sh wrap
go run ./amd/samples/fir -timing -verify -metric-file-name=fir
```

When the filter output matches the CPU reference, you’ll see **`Passed!`**. [Read the kernel time in `fir.sqlite3`](../../experiments/results/#browse-the-database).

## NVIDIA · Vector Add

```sh wrap
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd
```

Look for **1 kernel** and **16 warps**, followed by the simulated time and cycle count. [Inspect the recorded instructions](../nvidia/#inspect-one-launch).

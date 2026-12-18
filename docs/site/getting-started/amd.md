---
title: Run an AMD kernel
description: Run an embedded FIR kernel and verify its output against a CPU reference.
---

From the repository root after [installation](../installation/), run a finite impulse response (FIR) filter. Go builds the host program and runs it with the bundled GPU kernel.

## Run and verify

```sh
go run ./amd/samples/fir -timing -verify -metric-file-name=fir
```

Look for **`Passed!`** in the log. The result file is **`fir.sqlite3`** in your current directory. Repeating the command replaces that file.

- `-timing` runs the timing model. Omit it for functional emulation.
- `-verify` checks the computed output against a CPU reference. [Timing accuracy](../../validation/amd/) requires hardware measurements.
- `-metric-file-name=fir` gives the database a predictable name.

## What did you run?

FIR defaults to 4,096 samples, 16 taps and 256 threads per workgroup. That gives 16 workgroups.

The current default is [MI300X](../../amd/instinct/). If your checkout predates the change from R9 Nano, add `-gpu=mi300x -arch=cdna3`. Keep the device fixed when you compare input sizes.

## Run again without rebuilding

If you plan to run several experiments, build once and reuse the executable:

```sh
go build ./amd/samples/fir
./fir -timing -verify -metric-file-name=fir
```

Use `./fir -help` for available flags. To inspect a longer simulation while it runs, see [live monitoring with AkitaRTM](../../experiments/monitoring/).

[Next: Understand simulation results →](../../experiments/results/)

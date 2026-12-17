---
title: Run your first GPU simulation
description: Run an embedded FIR kernel and verify its output against a CPU reference.
---

From the repository root after [installation](../installation/), run a finite impulse response (FIR) filter. Go builds the host program and runs it with the bundled GPU kernel.

## Run and verify

```sh
go run ./amd/samples/fir -timing -verify -metric-file-name=fir
```

Look for **`Passed!`** in the log. The result file is **`fir.sqlite3`** in your current directory. Repeating the command replaces that file.

- `-timing` runs the timing model. Omit it for functional emulation.
- `-verify` checks the computed output against a CPU reference. [Timing accuracy](../validation/) requires hardware measurements.
- `-metric-file-name=fir` gives the database a predictable name.

## What did you run?

FIR defaults to 4,096 samples, 16 taps and 256 threads per workgroup. That gives 16 workgroups.

The GPU depends on your checkout. To reproduce the [MI300X placement example](../instinct/) on a version that defaults to R9 Nano, append `-gpu=mi300x -arch=cdna3`. Keep the same device for both runs on the next page.

## Run again without rebuilding

If you plan to run several experiments, build once and reuse the executable:

```sh
go build ./amd/samples/fir
./fir -timing -verify -metric-file-name=fir
```

Use `./fir -help` for available flags. To inspect a longer simulation while it runs, see [live monitoring with AkitaRTM](../observability/).

[Next: Understand simulation results →](../results/)

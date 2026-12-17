---
title: Run your first GPU simulation
description: Run an embedded FIR kernel on the MI300X model and check its output against a CPU reference.
---

Simulate a finite impulse response (FIR) filter on one MI300X. The filter computes each output sample from a weighted window of input samples. The benchmark checks the GPU result against the same calculation on the CPU.

Start in the repository root after [installation](../installation/). If you already ran the homepage command and have `fir.sqlite3`, you can [read the results](../results/) now.

## Build the sample

```sh
go build -o fir-sim ./amd/samples/fir
```

This builds a host executable with a precompiled GPU kernel. Keep it for the next page so you can change inputs without rebuilding.

## Run and verify

The command creates `fir.sqlite3` in your current directory. **An existing file with that name will be replaced.** Choose another base name if you want to keep it.

```sh
./fir-sim -gpu=mi300x -arch=cdna3 \
  -timing -verify -disable-rtm \
  -length=4096 -taps=16 -block-size=256 \
  -metric-file-name=fir
```

Look for **`Passed!`** in the log. This means the computed outputs passed the benchmark's CPU check. To assess timing accuracy, [compare against hardware measurements](../validation/).

## What did you run?

- **Device** — `-gpu=mi300x` selects the hardware model. `-arch=cdna3` selects the matching instruction set.
- **Workload** — 4,096 samples, 16 filter taps and 256 threads per workgroup give 16 workgroups. [See their placement](../instinct/).
- **Execution** — `-timing` models execution time. Omit it for a functional check. Keep `-verify` to check the output in either mode.
- **Monitoring** — `-disable-rtm` turns off live monitoring. For a longer run, [inspect intermediate state with AkitaRTM](../observability/).

## If the run fails

Run `./fir-sim -help` to check the flags supported by your checkout. If Go cannot find the module, return to the directory containing MGPUSim's `go.mod`. If verification fails, check the same input in functional mode before interpreting timing results.

[Next: Understand simulation results →](../results/)

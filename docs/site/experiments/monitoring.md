---
title: Monitor a simulation
description: Inspect AMD component state with AkitaRTM or follow NVIDIA replay progress in the terminal.
---

## Live monitoring with AkitaRTM

The [AMD samples](../../getting-started/amd/) start AkitaRTM by default. Increase the FIR input size so the process stays alive long enough to inspect.

```sh
go run ./amd/samples/fir -timing -length=65536
```

Open the URL printed after **Monitoring simulation with**. Add `-akitartm-port=8080` for a fixed port. The monitor closes when the simulation ends. If the run finishes too quickly, increase `-length`.

1. Watch simulated time advance, then pause.
2. Select a component and compare the number of entries in a buffer with its capacity.
3. Resume, let simulated time advance and inspect the buffer again. If it stays full, check whether the downstream component is accepting requests.

A single full buffer can reflect a brief burst. [Record a Daisen trace](../daisen/) to see when requests stopped moving. The AMD flag `-disable-rtm` turns off the live monitor and leaves trace recording available.

## NVIDIA replay progress

The NVIDIA command reports progress in the terminal. It does not start AkitaRTM.

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd -progress 5s
```

The interval is in wall time. The bundled example can finish before the first update. With a longer [trace](../../nvidia/collection/), compare successive lines on standard error. Look for changes in simulated time, remaining kernels, waiting thread blocks, warp and instruction counts, and unsent or in-flight memory requests.

After completion, use the [per-launch timing report](../results/#nvidia-replay-results) to locate the slow kernels.

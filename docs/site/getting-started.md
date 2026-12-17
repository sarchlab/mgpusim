---
title: Run your first GPU simulation
description: Simulate a finite impulse response filter and read its kernel timing.
---

Run a finite impulse response (FIR) filter on the MI300X timing model. The sample embeds its compiled AMD kernel. You need Go 1.27 or later, a C compiler and the SQLite CLI on the host. You can run this example without a GPU or ROCm.

## Run and verify

```sh
git clone https://github.com/sarchlab/mgpusim.git
cd mgpusim
go run ./amd/samples/fir -gpu=mi300x -arch=cdna3 \
  -timing -verify -disable-rtm -metric-file-name=fir
```

Look for `Passed!` in the log. The sample compares the filter result with a CPU reference. This checks numerical correctness. Timing accuracy requires a separate comparison with measured hardware.

## Read the timing results

```sh
sqlite3 -header -column fir.sqlite3 "
  SELECT Location, round(Value * 1e6, 3) AS time_us
  FROM mgpusim_metrics WHERE What = 'kernel_time';"
```

The driver measures kernel busy time across GPUs. Each command processor measures busy time on its own GPU. Their measurement boundaries differ. Do not add these rows together or interpret them as elapsed time on your host.

## Change the workload

Repeat with `-length=8192` and `-metric-file-name=fir8192`. Compare the same command processor row across the two databases. For a faster check of the output alone, omit `-timing`.

[See how the sample works](https://github.com/sarchlab/mgpusim/blob/main/amd/samples/fir/fir.go)

## See activity during and after a run

The quick start disables the live monitor. [Enable AkitaRTM or record a trace for Daisen](../observability/) to inspect component state and compare events on a timeline.

## Try an architecture change

[Schedule workgroups across two GPUs](../workgroup-scheduling/) and compare remote requests and kernel time.

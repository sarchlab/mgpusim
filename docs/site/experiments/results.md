---
title: Read simulation results
description: Compare AMD kernel times in SQLite and inspect NVIDIA launch durations and opcode counts in JSON.
---

The [AMD FIR run](../../getting-started/amd/) writes `fir.sqlite3`. For the [NVIDIA example](../../getting-started/nvidia/), skip to [NVIDIA replay results](#nvidia-replay-results). Both report simulated GPU time. The elapsed time on your computer measures the cost of simulation.

## Browse the database

After the AMD run finishes, open `fir.sqlite3` in [SQLite Viewer for VS Code](https://marketplace.visualstudio.com/items?itemName=qwtel.sqlite-viewer) or [DB Browser for SQLite](https://sqlitebrowser.org/dl/). Choose **Browse Data** in DB Browser. Select `mgpusim_metrics` and filter `What` by `kernel_time`. Read `Location`, `Value` and `Unit` together.

## Read the timing results

From the directory containing the database, use the SQLite CLI to convert seconds to microseconds (µs). Read-only mode prevents SQLite from creating an empty file if the path is wrong.

```sh
sqlite3 -readonly -header -column fir.sqlite3 "
  SELECT Location, round(Value * 1e6, 3) AS time_us
  FROM mgpusim_metrics
  WHERE What = 'kernel_time'
  ORDER BY Location;"
```

| Location | What the row measures |
| --- | --- |
| `Driver` | Kernel busy time as seen by the driver across GPUs. |
| `GPU[1].CommandProcessor` | Kernel busy time seen by the first GPU's command processor. |

For this single launch, the driver starts tracking work before the command processor receives it and waits for completion. **Do not add the two rows.** Their intervals overlap.

## Double the input

Use the same checkout and device. Change only the input length and output file name.

```sh
go run ./amd/samples/fir -timing -verify -metric-file-name=fir8192 -length=8192
```

Check for `Passed!` again. Compare the same command processor row in both files.

```sh
for db in fir.sqlite3 fir8192.sqlite3; do
  sqlite3 -readonly -header -column "$db" "
    SELECT '$db' AS run, round(Value * 1e6, 3) AS time_us
    FROM mgpusim_metrics
    WHERE What = 'kernel_time'
      AND Location = 'GPU[1].CommandProcessor';"
done
```

## Interpret the change

The grid grew from 16 to 32 workgroups. Does the kernel take twice as long? Workgroups can overlap across compute units, and both runs pay launch overhead. [Inspect a trace in Daisen](../daisen/#trace-replay-with-daisen) to see which wavefronts ran concurrently.

To test an architecture change, [vary the workgroup mapping](../workgroup-scheduling/) while keeping the workload fixed.

## NVIDIA replay results

From the repository root, replay the bundled Vector Add excerpt with both JSON reports enabled.

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd \
  -device H100 -kernel-times times.json -opcode-mix mix.json
cat times.json
```

Expect **1 kernel, 16 warps and 272 warp instructions**. Only two thread blocks are present. The terminal reports microseconds and core cycles from simulation start through the last kernel's completion, including launch overhead. Replay skips host copies in `kernelslist.g`.

Each entry in `times.json` gives one launch in trace order. Match repeated kernel names by zero-based `index`. The duration `cycles = end_cycle - start_cycle` excludes the driver's preceding launch overhead. For this H100 model, divide `cycles` by 1,755 MHz to get microseconds. For another device, use its printed clock.

## Inspect the instruction mix

Open `mix.json`. Its `total` should match the instruction count for this example. The `opcodes` list sorts dynamic warp instruction counts from highest to lowest across all launches.

Check the `match` and `template` fields for frequent instructions. An `exact` or `family` match selects a table entry or instruction family. A `similar` match borrows another opcode's timing, and `default` uses a one-cycle approximation. Check the [model limits](https://github.com/sarchlab/mgpusim/blob/main/docs/nvidia.md#timing-accuracy) before relying on a kernel dominated by these instructions.

---
title: Understand simulation results
description: Read kernel time from SQLite and compare two FIR inputs using the same measurement boundary.
---

The [first simulation](../getting-started/) wrote `fir.sqlite3`. How long did the filter take **on the simulated GPU**?

## Browse the database

**VS Code** — Install [SQLite Viewer](https://marketplace.visualstudio.com/items?itemName=qwtel.sqlite-viewer) (`qwtel.sqlite-viewer`). After the run finishes, open `fir.sqlite3`, select `mgpusim_metrics` and filter `What` by `kernel_time`. If VS Code opens a text editor, use **Reopen Editor With… → SQLite Viewer**.

The free viewer is read-only and loads files smaller than 200 MB. For larger traces or SQL queries, use DB Browser or the SQLite CLI.

**Desktop** — Install [DB Browser for SQLite](https://sqlitebrowser.org/dl/). Once the simulation finishes:

1. Choose **Open Database** and select `fir.sqlite3`.
2. Open **Browse Data** and choose the `mgpusim_metrics` table.
3. Filter the `What` column by `kernel_time`. Read `Location`, `Value` and `Unit` together.

## Read the timing results

For a terminal view, run this command from the directory containing the database. Read-only mode prevents SQLite from creating an empty database if you mistype the path.

```sh
sqlite3 -readonly -header -column fir.sqlite3 "
  SELECT Location, round(Value * 1e6, 3) AS time_us
  FROM mgpusim_metrics
  WHERE What = 'kernel_time'
  ORDER BY Location;"
```

The reporter stores kernel time in seconds. Multiplying by one million gives microseconds (µs).

| Location | What the row measures |
| --- | --- |
| `Driver` | Kernel busy time as seen by the driver across GPUs. |
| `GPU[1].CommandProcessor` | Kernel busy time seen by the first GPU's command processor. |

For this single launch, the driver starts tracking work before the command processor receives it and waits for completion. **Do not add the two rows.** Their intervals overlap. Neither row measures how long the simulator ran on your computer.

## Double the input

Use the same checkout and device. Change only the input length and the output file name:

```sh
go run ./amd/samples/fir -timing -verify -metric-file-name=fir8192 -length=8192
```

Check for `Passed!` again. Open `fir8192.sqlite3` in your viewer and compare the `GPU[1].CommandProcessor` row in both files. Alternatively, use the terminal:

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

The grid grew from 16 to 32 workgroups. Does the kernel take twice as long? Workgroups can overlap across compute units, and both runs pay launch overhead. A small time increase alone cannot tell you which effect dominates. [Inspect a trace in Daisen](../observability/#trace-replay-with-daisen) to see which wavefronts ran concurrently.

You have changed the workload. Next, keep the workload fixed and change the simulator's scheduling policy.

[Next: Your first architecture experiment →](../workgroup-scheduling/)

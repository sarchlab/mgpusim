---
title: Understand simulation results
description: Read kernel time from SQLite and compare two FIR inputs using the same measurement boundary.
---

The [first simulation](../getting-started/) wrote `fir.sqlite3`. How long did the filter take **on the simulated GPU**?

## Read the timing results

Run this command from the directory containing the database. Read-only mode prevents SQLite from creating an empty database if you mistype the path.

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

Keep the same binary, GPU, tap count and workgroup size. Double the input to 8,192 samples and write a separate database. If you used the homepage shortcut, first build the executable with `go build -o fir-sim ./amd/samples/fir`.

```sh
./fir-sim -gpu=mi300x -arch=cdna3 \
  -timing -verify -disable-rtm \
  -length=8192 -taps=16 -block-size=256 \
  -metric-file-name=fir8192
```

Check for `Passed!` again. Compare the same command processor in both runs:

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

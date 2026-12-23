---
title: Analyze traces with Daisen
description: Record AMD or NVIDIA simulation events, inspect memory requests and reproduce the FIR timeline.
---

## Trace replay with Daisen

Daisen displays events recorded by the simulator. Start with a short run because detailed tracing can add substantial storage and wall time. Pick a fresh output name each time. Both commands below append `.sqlite3` and replace a previous recording with the same name.

### Record AMD wavefronts

Run the FIR filter from the repository root. Add `-disable-rtm` if you do not need [live monitoring](../monitoring/).

```sh
go run ./amd/samples/fir \
  -timing -verify -length=256 -trace-vis -metric-file-name=fir-trace
```

After the simulation finishes, start the viewer from the same checkout using the Akita version selected by the Go module.

```sh
go run github.com/sarchlab/akita/v5/daisen/cmd/daisen@$(go list -m -f '{{.Version}}' github.com/sarchlab/akita/v5) \
  -sqlite fir-trace.sqlite3 -open
```

Daisen serves the recording at `http://localhost:3001` by default. Select a compute unit and zoom into the launch. Compare wavefront lifetimes with the vector memory (VMem) and local data share (LDS) instructions. If a wave appears to stall, follow its outstanding requests and check when the next instruction starts.

### Record NVIDIA memory activity

The [SASS trace](../../nvidia/traces/) provides the input. The following replay produces a separate Daisen recording of simulated component activity.

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd \
  -trace-vis -output vectoradd-trace
```

Stop the previous viewer with **Ctrl+C** and run the viewer command above with `-sqlite vectoradd-trace.sqlite3`. Look for requests at the cache banks. To see which events the model recorded, open `sqlite3 -readonly vectoradd-trace.sqlite3` and run this query.

```sql
SELECT Kind, What, count(*) AS events
FROM [akita$trace]
GROUP BY Kind, What
ORDER BY events DESC;
```

Use the [NVIDIA JSON reports](../results/#nvidia-replay-results) for launch durations and opcode counts. The wavefront query below is specific to AMD.

## Reproduce the homepage timeline

The recorded MI300X example has a **5.493 µs** driver launch. Its four wavefronts span 1.274 to 4.690 µs. Each bar merges overlapping events on one row, so its width measures time with at least one active task. Timing can change with the simulator revision.

Open `sqlite3 -readonly fir-trace.sqlite3` and run this query. It sets the first driver launch to time zero and converts picoseconds to rounded nanoseconds.

```sql
WITH launch AS (
  SELECT StartTime AS t0, EndTime AS t1
  FROM [akita$trace] WHERE What = '*driver.LaunchKernelCommand'
  ORDER BY StartTime LIMIT 1
), events AS (
  SELECT CASE Kind WHEN 'Driver Command' THEN 'Driver'
                   WHEN 'wavefront' THEN 'Wavefronts' ELSE What END AS lane,
         StartTime - t0 AS s, EndTime - t0 AS e
  FROM [akita$trace], launch
  WHERE StartTime >= t0 AND EndTime <= t1
    AND (What = '*driver.LaunchKernelCommand' OR Kind = 'wavefront'
         OR (Kind = 'inst' AND What IN ('VMem', 'LDS')))
), previous AS (
  SELECT *, max(e) OVER (PARTITION BY lane ORDER BY s, e
    ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS last_end
  FROM events
), spans AS (
  SELECT *, sum(CASE WHEN last_end >= s THEN 0 ELSE 1 END)
    OVER (PARTITION BY lane ORDER BY s, e) AS segment FROM previous
)
SELECT lane, round(min(s)/1000.0) AS start_ns, round(max(e)/1000.0) AS end_ns
FROM spans GROUP BY lane, segment ORDER BY lane, start_ns;
```

See the [Daisen viewer source](https://github.com/sarchlab/akita/tree/main/daisen) for the replay implementation.

---
title: Monitor and replay a simulation
description: Inspect a running model with AkitaRTM and analyze its saved trace in Daisen.
---

With **AkitaRTM**, check intermediate results early in a long run so you can catch problems before spending days on a simulation. In **Daisen**, follow a stalled request across simulated hardware components to see what blocked it and when it resumed.

## Live monitoring with AkitaRTM

From the MGPUSim repository root, run the FIR sample without the quick start's `-disable-rtm` flag.

```sh
go run ./amd/samples/fir -gpu=mi300x -arch=cdna3 \
  -timing -verify -length=65536 -akitartm-port=8080
```

Open the URL printed after **Monitoring simulation with** while the process is alive. You can omit the port flag and use the port assigned at startup. The monitor closes when the simulation terminates. Use a larger input if the program finishes before you can inspect it.

Check how far simulated time has advanced. Pause the simulation to inspect a component, look at its buffers and compare occupancy with capacity. Resume to see whether queued requests drain. A full buffer in one snapshot alone does not establish a bottleneck.

## Trace replay with Daisen

Start with a short trace. Recording detailed events can add substantial storage and wall time. An explicit metric filename replaces a previous recording with the same name.

```sh
go run ./amd/samples/fir -gpu=mi300x -arch=cdna3 \
  -timing -verify -length=256 -trace-vis -metric-file-name=fir-trace
```

After the simulation finishes, start the viewer from the same checkout. Use the Akita version selected by the Go module.

```sh
go run github.com/sarchlab/akita/v5/daisen/cmd/daisen@$(go list -m -f '{{.Version}}' github.com/sarchlab/akita/v5) \
  -sqlite fir-trace.sqlite3 -open
```

Daisen serves the replay at `http://localhost:3001` by default. Select a compute unit and zoom into the kernel interval to compare wavefront activity with memory instructions. Trace recording and live monitoring are independent. You can add `-disable-rtm` to the recording command for a headless run.

## Reproduce the homepage timeline

The chart shows a 256-sample FIR simulation on the MI300X model. The driver launch lasted 5.493 µs. Four wavefronts were active for part of that interval. Each bar combines overlapping events of the same kind. VMem denotes vector memory instructions and LDS denotes local data share instructions.

Open `sqlite3 fir-trace.sqlite3` and run this query. It uses the first application launch as time zero. The database stores times in picoseconds. The chart rounds the endpoints to nanoseconds. Values can change with the simulator revision.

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

See the [AkitaRTM monitor](https://github.com/sarchlab/akita/tree/main/monitoring) and [Daisen viewer](https://github.com/sarchlab/akita/tree/main/daisen) for the implementation.

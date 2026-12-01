# MI300X L2 directory issue window

Rodinia Gaussian launches one `fan1` and one `fan2` kernel per elimination step.
A write waiting for earlier readers of its cache line can hold independent reads
behind it at the L2 directory output. Akita v5.4.0 lets an independent request
in the issue window pass that write. A younger request to the same line still
waits. The MI300X L2 directory uses `last-stage-blocking` so its parallel lanes
deliver lookups to this queue in order.

## Calibration

We swept every integer window from 1 through 64 at matrix sizes 64, 128 and 256. We reserved
192 and 384 to check the selected window against FIFO. The compared settings
use the same ordered directory pipeline, 64-entry directory output queue,
1,680 MHz core/cache clock and device-wide 4 MiB L2 interleaved over 16 slices.
The effective window cannot exceed the capacity of the directory output queue.

The hardware reference contains median dispatch times from GPU Benchmarks v1.2
(`7f2c5552`) on an AMD Instinct MI300X VF running ROCm 10.2.0, with the core
clock capped at 1,680 MHz. [Reference data](../README.md#reference-data)

We paired dispatches by launch order, kernel and grid/workgroup geometry. For
each pair, with simulated time `s` and hardware time `h`, the absolute
percentage error is
`100 * abs(s - h) / min(s, h)`. Each kernel receives its own mean over
dispatches. At each matrix size we average the `fan1` and `fan2` means with
equal weights, then give each training size equal weight in the selection
score. Summing dispatch times provides a secondary measure of total GPU time.

## Results

Window 31 had the lowest training score, 13.7372%, followed by window 32 at
13.7469%. The ordered FIFO control scored 51.9181%. At size 128 the platform
default reproduced the explicit window-31 run's start and end timestamps for
all 254 dispatches. At size 64 the equal-kernel score improved from 11.99% to
10.62%, while the absolute error in the sum of kernel times increased from
2.13% to 8.24%. The fitted window is a simulator parameter.

Each cell below gives the mean absolute percentage error, with the FIFO control
on the left and window 31 on the right. The all-sizes row weights all five
matrix sizes equally.

| Matrix sizes | `fan1` | `fan2` | Equal-kernel score | Total GPU time |
|---|---:|---:|---:|---:|
| Training (64, 128, 256) | 20.59 → 20.59 | 83.24 → 6.89 | 51.92 → 13.74 | 33.32 → 12.08 |
| Held out (192, 384) | 21.94 → 21.94 | 243.59 → 7.03 | 132.77 → 14.48 | 112.63 → 12.80 |
| All five | 21.13 → 21.13 | 147.38 → 6.94 | 84.26 → 14.04 | 65.04 → 12.37 |

[Training scores](window-scores.csv) contains all 64 candidates.
[Paired dispatches](paired-launches.csv.gz) contains 2,038 launches across the
five sizes with hardware, FIFO and selected-window durations in nanoseconds.

The 17 larger reference sizes, from 512 through 8192, all ran out of simulated
device memory with the FIFO control. The scores cover only sizes with complete,
numerically verified runs.

## Regression controls

The following controls verified successfully and produced identical simulated
durations at windows 1 and 31.

| Workload | Configuration | GPU time |
|---|---|---:|
| `cache_latency` | 256 KiB footprint, 64 B spacing, four laps, seed 42, measured dispatch after the primer | 14,029,374.100 ns |
| `memory_bandwidth` | 1 MiB device-to-device copy, 262,144 elements | 2,235.415 ns |
| `strided_access` | Global non-temporal reads, 8 waves, 64 reads per lane, 4 B lane stride | 4,069.800 ns |
| `strided_access` | Same settings, 128 B lane stride | 59,742.760 ns |

The pointer-chase primer took 1,337,116.725 ns in both runs. The strided-read
control used the benchmark and sample from [MGPUSim #389 at
`189282c6`](https://github.com/sarchlab/mgpusim/tree/189282c64d6d48f04fdbafd82e4317f65d668b7d)
in a separate validation build.

## Reproduce a case

Run from the repository root. Each invocation needs its own output directory
to retain its SQLite file. Set the issue window to 1 for FIFO, or omit the flag
to use the MI300X preset.

```sh
work=$(mktemp -d)
go build -o "$work/gaussian" ./amd/samples/rodinia_gaussian
cd "$work"
./gaussian -arch=cdna3 -gpu=mi300x -timing -kernel-only-tracing -verify \
    -disable-rtm -report-kernel-dispatches -metric-file-name=timing \
    -mi300x-l2-dir-issue-window=1 -size=128
sqlite3 timing.sqlite3 'SELECT Kernel, GridX, GridY, GridZ, GroupX, GroupY, GroupZ,
    (EndPS-StartPS)/1000.0 AS ns
    FROM mgpusim_kernel_dispatches ORDER BY StartPS, TaskID;'
```

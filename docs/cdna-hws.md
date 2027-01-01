# Work-group dispatch on CDNA

The GPU command processor (CP) admits launches and handles GPU-wide fences.
Each XCD has one hardware scheduler (HWS) component. It models queue
assignment, asynchronous compute engines (ACEs), and the work-group issue
limit of the shader processor input (SPI) together.

For a launch with ten work-groups on eight XCDs, the CP sends eight
partition requests. Logical stripe 0 issues groups 0 and 8, stripe 1
issues groups 1 and 9, and the others issue one group each. Each CP link
addresses a physical XCD. The indices are relative to
the selected range of the grid. A smaller launch skips empty partitions.
Each HWS returns a single completion after all its groups retire. The CP
waits for every participating XCD before completing the launch.

## Queue and issue policy

The MI300X and MI355X presets use four ACEs per XCD and eight queue slots
per ACE. Set `NumACEs` and `QueuesPerACE` on `cdna.Device` to change
these modeling assumptions. The CP's dispatcher count independently
limits the number of concurrent launches.

* Queue IDs stripe across ACEs, then slots. A busy slot stalls the head
  of the local launch link. There is no queue migration or preemption.
* Each slot keeps the CU placement cursor for its next launch. Unlike
  the CP's per-dispatcher cursor, this preserves placement across launches
  of a stream even if the dispatcher changes. Streams that map to the same
  slot share its cursor.
* ACEs and their resident slots take turns. The HWS searches for a
  work-group that fits a local CU and reserves its resources before issue.
* All ACEs on one XCD share the original per-XCD issue limit.
  The minimum interval in cycles is the larger of `MinWGCycles` and
  `ceil(waves × WaveCycles / WavesPerPeriod)`. Other XCDs issue independently.

CP progress counters update at partition boundaries. The HWS slots track
admitted launches independently of the command processor's packet window.

## MI300X placement within an XCD

On an MI300X (gfx942, 304 CUs), the first thread of each 16 × 16 work-group
recorded its XCC ID and the SE and CU fields of HW_ID. Each of 12 processes
launched 8, 16, 32, 64 and 304 work-groups 100 times per size on one stream,
waiting for an event after each launch. Within each XCD we observed a cycle
through shader engines (SEs) 0, 1, 3, 2. Each SE advanced its own CU cursor.
For 16 work-groups, launches 18, 19 and 20 apart shared 8, 0 and 8 CUs,
respectively. A flat stride of two would predict 0, 16 and 0.

The MI300X preset lists CU counts in **issue order**. Its mapping onto
the existing local CU numbers is as follows.

| Observed SE | Active CUs | Local CU indices | Shader arrays within XCD |
| --- | ---: | --- | --- |
| 0 | 9 | 0–8 | 0–4 |
| 1 | 10 | 9–18 | 5–9 |
| 3 | 9 | 19–27 | 10–14 |
| 2 | 10 | 28–37 | 15–19 |

### Starting position

In a separate MI300X probe, we created four or eight HIP streams and
selected one before launching five eight-group kernels, waiting after
each launch. We set `GPU_MAX_HW_QUEUES` to the stream count and repeated
each condition in 16 fresh processes. We also selected each of eight
AQL queues. Each wave read `HW_REG_XCC_ID`. In creation order the eight
queues started on XCDs 7, 0, 1, 2, 3, 4, 5 and 6. Four HIP streams started
on 3, 4, 5 and 6. With one through seven AQL queues, selecting the last
queue always gave XCD 6. The placement rule for these tests is

```text
first XCD = (6 - number of newer queues) mod 8
physical XCD = (first XCD + group index) mod 8
```

The driver counts newer queues in the same process on the same device
at submission. This assumes one hardware queue per HIP stream. It does
not model a runtime multiplexing several streams onto one queue.
Each launch starts its stripes afresh. The HWS maintains
the local rotation of each queue slot across launches. With no preceding
copies, a probe in a new process started at SE 1 on each XCD and cycled
through 1, 3, 2 and 0. A 4-byte copy advanced only XCD 6. A 16 KiB copy
advanced XCDs 6 and 7. A copy that runs as a kernel advances the model's
cursors in the same way as any other kernel. Concurrent queues and
creating more queues mid-execution remain modeling assumptions.

The starting CU in each SE depended on previous activity on the device.
Use `-mi300x-cu-start` to initialize all 32 cursors from an independent
probe. Supply comma-separated CU numbers in ascending XCD order, and
within each XCD in **hardware SE order 0, 1, 2, 3**. The ranges are
0–8, 0–9, 0–9 and 0–8. Account for work between that probe and the first
simulated dispatch. Each slot starts with its own copy of these cursors.
Without the flag the initial CU is zero in every SE. The simulator
cannot infer the prior work on a physical GPU from the kernel binary.
MI355X retains its stripe from XCD 0 and flat CU cursor.

For a 512-group grid with 64 threads per group, each XCD receives
64 groups. In the first of three successive launches, each XCD visited
SEs 1, 3, 2 and 0 nine times, then 1 and 2 to cover the two remaining CUs.
The next group returned to SE 1, the first SE of the launch. The remaining
26 groups left the cursor at SE 2 for the second launch. On the third
launch it started at SE 1 again. Using one independent 32-group probe
before each of two runs, this rule reproduced all 3,072 group placements.

A sweep starts at the grid's initial SE only if it belongs to that same
grid. At a grid boundary the next launch instead starts at the successor
of the last SE used. This holds even for exact multiples of 38 groups
per XCD. With 304 or 608 groups, successive launches started at SEs 1, 0
and 0 on all eight XCDs. With 305 groups, XCD 6 received one extra group
and its three starting SEs changed to 1, 3 and 2. The other seven XCDs
kept the 1, 0 and 0 sequence.

Within an SE, search
from its next CU, then try the remaining SEs in turn. Prefer unused CUs
and allow reuse if only previously visited CUs can accept the work-group.
If all are blocked, retry the same group without advancing either cursor.
Checkpoints preserve both cursors and the current sweep. Behavior under
resource contention remains a modeling assumption.

### Experimental XCD readiness

`-mi300x-xcd-skew` applies an empirical delay at the HWS before the first
group of a partition can issue. A waiting queue leaves the issue port
available to other queues. For a queue still resident in the same slot
on this XCD the scheduler uses the reuse delay. A new occupant sees the
first delay. Ordinary simulations keep both delays at zero by default.
Release and manual preview tasks enable
[calibration mode](cdna-calibration-mode.md), which applies this profile
only to MI300X. The standalone option `-mi300x-xcd-skew` selects the
same profile without the instruction timing probe.

| HWS delay (ns) | XCD 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| First | 2360 | 110 | 0 | 770 | 570 | 750 | 870 | 90 |
| Reuse | 560 | 0 | 305 | 275 | 360 | 380 | 335 | 340 |

**First row.** A queue that has been used before loses its state on an XCD
after a short idle time, and the next launch starts that XCD later. We ran
three synchronized launches on one queue and controlled the wait before
each. The grid had eight groups of 256 threads, one per XCD, with
a 1,680 MHz cap, and each wave recorded its XCD ID and a 100 MHz clock. Eight
processes each used eight HIP queues, with Empty Kernel and Vector Add.
We subtracted the earliest first read in each launch and took the median
per XCD, rounded to 10 ns.

| Measured start (ns) | Launches | XCD 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Idle for at least 200 us | 1,408 | 2360 | 110 | 0 | 770 | 570 | 750 | 870 | 90 |
| Idle for at most 105 us | 1,280 | 0 | 90 | 270 | 290 | 370 | 360 | 320 | 300 |
| New queue, 1 ms after creation | 20 | 985 | 0 | 345 | 460 | 610 | 1020 | 590 | 455 |

XCD 0 started last in 99.9% of the idle launches, and the two kernels agreed
within 60 ns on every XCD. The first row of the model is this idle profile.

**Reuse row.** The reuse row comes from an earlier run on one queue. 16
processes made five synchronized launches each, with eight groups of 64
threads, and the 64 launches after the first supply the medians. It
does not reproduce the early start of XCD 0 in the table above.

**What the model leaves out.** The simulator has no host idle time, so it
cannot tell these states apart. It treats every first use of a slot as
the idle state.

- A kernel that is the first work ever submitted to its queue, as in
  Empty Kernel, starts about 1.4 us sooner on hardware than in the model.
  The previous first row (`830, 0, 270, 400, 360, 640, 540, 370` ns) was
  fitted to Empty Kernel alone. It raised the first-launch error in all 32
  other small configurations we had tested.
- Between about 125 and 130 us of idle time XCDs 1 to 7 have gone idle and
  XCD 0 has not. XCD 0 then starts 4 to 5 us before the others.

**Validation.** We replayed 573 release configurations from 102 benchmarks
with the previous and the new first row, and changed nothing else. The set
has 31 Empty Kernel configurations and at most 14 from any other benchmark.
The error is the larger wave-clock span divided by the smaller, minus one,
against the release reference.

| Median error | Configurations | Previous row | New row |
| --- | ---: | ---: | ---: |
| First launch, at least 3 groups | 446 | 44.1% | 10.0% |
| Whole program, same configurations | 446 | 24.0% | 8.7% |
| First launch, 1 or 2 groups | 97 | 6.9% | 6.9% |
| First launch, Empty Kernel | 30 | 21.4% | 130.3% |

The first two rows leave out Empty Kernel. Among those 446 configurations the
first launch improved by more than one point in 358 and worsened in 47.

- The gain is largest for first launches of 3 to 10 us on hardware (81.5% to
  11.0%, 238 configurations).
- First launches under 3 us got worse (24.7% to 46.2%, 47 configurations).
  Hardware starts some of them in a faster state that the model leaves out.
- Programs with more than 20 launches hardly change (4.9% to 5.0%, 33
  configurations), because the first launch is a small part of them.
- A later launch also sees the first delay on each XCD that it is the first
  to use, for example when the first launch has a single group.

Clock reads include instruction delivery and cannot isolate HWS latency.
The profile applies to every workload when enabled. AQL reuse, different
synchronization modes and other devices may show different behavior.
The model leaves the clock samples unmodified.

### Instruction and scalar cache sharing

The Linux KFD topology on the measured MI300X gives a second observation,
independent of dispatch order. Under
`/sys/class/kfd/kfd/topology/nodes/<node>/caches/*/properties`, group the
level-1 entries by size and compare `processor_id_low` and `sibling_map`.
The 64 KiB instruction and 16 KiB scalar caches have the same 160 groups.
For each cache type, 144 groups have two active CUs and 16 have one.
There are 304 private 32 KiB vector caches.

The model uses one shader array per group. Pair adjacent CUs starting at
CU 0 **within each SE**. In the table above, local CU 8 has an array of
its own and CUs 9 and 10 share the next array. The same split occurs
after CU 27. Thus each XCD has 20 arrays and 38 active CUs. The logical
CU order seen by the scheduler stays the same. Array and CU component
names change, so use the matching model version to interpret traces.

The model also groups the instruction and scalar translation paths, scalar
reorder buffer and vector store link by shader array. These are modeling
assumptions. KFD reports cache siblings and does not establish those other
sharing boundaries, cache hit rates or launch latency.

MI355X and custom geometries use uniform arrays. Explicitly selecting
19 two-CU arrays per XCD on MI300X preserves the previous flat cache
pairing and the same SE rotation. Other custom widths or CU counts use
the flat cursor. Different cache reuse can change simulated kernel times.

## Dispatch queues

A physical CDNA command queue uses a ring of 64 dispatch packets in GPU
memory by default. The CP can read up to four packets ahead per queue.
These are configurable simulator parameters. For a 32-slot ring in host
memory with two outstanding packet reads per queue, use
`timingconfig.MakeBuilder().WithAQLQueue(32, 2, true)`. Set the last
argument to `false` for device memory. Use `WithAQLQueue(0, 0, false)`
to compare with direct submission.

1. The runtime snapshots each dispatch and stages its code and kernel
   arguments on the target GPU. The driver can issue private uploads
   while an earlier kernel runs. Dirty destinations still require cache
   maintenance. User copies and event markers drain prior work in order.
2. Each ring slot holds one 64-byte AQL dispatch packet. For a GPU ring
   the host copy engine writes the packet to HBM. For a host ring the
   runtime writes CPU memory without charging CPU store time. The driver
   sends an eight-byte doorbell only after the packet and its inputs are
   visible. The queue ID, mapped slot address, executable metadata and
   register preload information accompany the notification as simulator
   metadata. The doorbell carries no grid or argument pointer.
3. The CP reads packet bytes from HBM or over PCIe and decodes the launch.
   Queues take turns fetching. Reads can finish out of order, but each
   queue dispatches in order through its previous release fence. A pending
   read on one queue allows another ready queue to proceed.
4. The packet's completion signal is a queue-local sequence number. The
   launch reply signals completion to the driver and frees the slot for
   reuse. Keeping it live through completion also protects kernels that
   use the dispatch pointer. A subsequent ordered launch can start before
   the reply reaches the CPU. Checkpoints preserve outstanding reads,
   prefetched bytes, ring indices and dispatch state.

A kernel with the dispatch pointer enabled may cache its own packet and
the neighboring slots in the same cache line. On a device ring the next
upload to each affected slot waits for the stream to drain and requests
cache maintenance. Each slot is cleared separately after all GPUs reply,
since a shorter sector may still be cached elsewhere. All slots of a
recycled device allocation start dirty. Host rings inherit `WriteHost`
semantics. Host reads by a CU route through RDMA, bypassing the local L2
and MALL, and launch invalidation covers L1 data caches.

The runtime produces ordered kernel dispatches. General HSA signal objects
and arbitrary user-written AQL packets are outside this interface. Unified
GPU launches, driver copy kernels, non-CDNA devices and functional emulation
retain direct submission.

## Interpreting times

CP dispatch tracking starts at actual admission, after the packet read.
For a series, compare the span from first dispatch to last completion as
well as individual kernel durations. A prefetched launch can arrive before
the idle threshold in `cp/admission.go`. It can then avoid the existing
idle exit delay, so short kernels can change duration as well as spacing.

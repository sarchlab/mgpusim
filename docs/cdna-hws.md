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
available to other queues. The option defaults to off. MI300X release and
manual preview calibrations enable it. MI355X omits it.

At dispatch admission the CP classifies all participating partitions
together. For timing only, the modeled queue rank is two plus the number
of younger queues, consistent with the MI300X starting position above.
Rank modulo four identifies a pipe. Each pipe remembers the most recent
rank, process and queue. Placement, CU rotation and arbitration still
use their existing inputs. A switch is a change of occupant on this pipe,
even if other pipes have been used in between.

The HWS selects the row using the **current dispatch's acquire scope**
from its AQL header. With the CDNA ring enabled, ordinary runtime kernel
launches encode Agent acquire and release. An explicit scope overrides
that default. Release scope and trailing completion barriers do not
select the profile. For None and legacy headers we retain the
scope-independent queue-history fit because the paired experiment
did not cover them.

| Acquire and pipe state (ns) | XCD 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Agent cold | 2310 | 20 | 0 | 760 | 740 | 860 | 920 | 130 |
| Agent reuse | 0 | 10 | 280 | 280 | 450 | 440 | 350 | 340 |
| Agent switch | 3170 | 20 | 0 | 650 | 630 | 740 | 845 | 185 |
| System cold | 2270 | 0 | 600 | 1390 | 1600 | 1660 | 1470 | 625 |
| System reuse | 0 | 10 | 1020 | 1040 | 1260 | 1250 | 1070 | 1060 |
| System switch | 3155 | 0 | 610 | 1315 | 1515 | 1565 | 1375 | 730 |

| Fallback delay (ns) | XCD 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Cold or unobserved pipe | 2440 | 0 | 800 | 1520 | 1690 | 1940 | 1585 | 860 |
| Same occupant | 0 | 10 | 1160 | 1140 | 1770 | 1750 | 1535 | 1500 |
| Switch | 3280 | 0 | 945 | 1630 | 1950 | 2090 | 1675 | 980 |

Each XCD has four independent pipe records. XCD 0 observes every
dispatch, including work that runs entirely on other XCDs. Its retention
window ends 130 µs after the last partition on the device finishes.
XCDs 1–7 observe only their own work and retain their records for 125 µs
after local completion. Outstanding work keeps the corresponding window
open. Empty grid selections leave history alone.

At expiry the XCD loses **all** its pipe owners and starts a brief exit.
A new arrival can reserve a slot but cannot cancel the exit. The CP
computes this transition on demand. For example, with the last device
completion at 10 µs, arrivals at 140 and 142 µs both face the same
143.04 µs exit deadline on XCD 0. Each HWS starts its profile delay at
the later of partition arrival and that absolute deadline. Link transit
and checkpoint recovery therefore cannot restart the exit interval.

If an ordinary XCD expires while XCD 0 still retains the same queue on
the requested pipe, the first returning dispatch uses the local cold
profile plus 5,000 ns. A subsequent hit on a different pipe cannot
recover an expired owner. A die with no recorded completion has no
known idle interval. The CP checkpoints occupancy, per-pipe state and
the deadlines of admitted work.

**Exit durations.** An Agent-fence probe on MI300X at a 1,680 MHz
setting dispatched a Vector Add, an empty barrier without a completion
signal and another Vector Add on the same queue. Moving the target
from 129 to 131 µs after the barrier moved XCD 0's first read relative
to barrier submission by only 0.15 µs. After the plateau it moved by
roughly 1 µs per extra microsecond. This motivates a non-interruptible
exit as one possible explanation. The fitted durations for XCDs 0–7
are approximately 3.04, 1.83, 1.85, 1.94, 1.62, 2.17, 1.79 and 2.04 µs.
We use only the transition lengths from this fit. Host submission
offsets and absolute first-read latencies would overlap simulated work.
The replay cannot reconstruct absent barriers or host delays. Its
AQL completion field carries a ring index, so it does not identify the
presence of a hardware signal. No extra signal delay is inferred.

**Parameter source.** In an independent MI300X probe we dispatched
eight work-groups of 256 threads on A, B and A in order. We used all
ordered pairs of eight AQL queues, 16 trials per pair. For the final A
we subtracted the earliest wave clock read across XCDs from each XCD's
first read and took per-XCD medians. A 220 µs delay after B provided
1,024 cold samples. With 15 µs we separated the 896 same-queue or
different-pipe samples from the 128 same-pipe switches. We repeated this
plan with Agent/Agent and System/System on one device. In a separate
same-queue probe, changing only the incoming acquire to System increased
the median spread of first reads by 800 ns for Empty Kernel and 810 ns
for Vector Add. Changing only the release shifted neither median. We
extrapolate this scope selection to cold starts and slot switches.

A separate staggered completion probe gave idle transitions near 130.1 µs globally
and 125.3 µs locally. We rounded the local wake increment from the
difference between the late and early XCD 1 medians (9.631 and 4.632 µs).
Applying that 5,000 ns increment uniformly to XCDs 1–7 is an assumption.
Adding that increment to the remaining exit time is also an assumption.
The two probes did not isolate these costs independently, so they may
overlap and the sum may overestimate the delay.

The staggered completion probe gave every XCD work before measuring its idle interval.
If an XCD has never completed a simulated partition and has none in
flight, a returning occupant therefore uses the cold profile on that XCD
without the increment. This assumption cannot distinguish a fast start
from a delayed one caused by activity outside the simulation.
Commit `b9275b49` applied the increment even without a prior completion.

These are empirical proxies for relative readiness, including effects
before the first clock read. The HWS still simulates subsequent issue and
execution. The model cannot recover host waits, unobserved packets or
hardware queue assignments missing from the simulated command stream.
It does not claim a particular ACE implementation or a hardware timeout.

The profile applies to every workload when enabled. AQL reuse, different
synchronization modes and other devices may show different behavior.
The model leaves the clock samples unmodified.

**Earlier evaluation of the fallback table.** The following comparisons
are for commit `63137083`, before the acquire-specific profiles. We replayed Empty Kernel S2, Vector Add,
Dropout, Reduction and hipBLASLt GEMM at three sizes each. For each run
we summed the wave-clock spans across launches, excluding inter-launch
gaps. Against 100 hardware runs per configuration, the mean absolute
error fell from 4.833 µs with the previous model to 3.041 µs with queue
history. Against the release references for the same 15 configurations,
the error rose from 1.829 µs to 2.314 µs. Forcing the new cold profile
on every dispatch yielded 1.205 µs on those release references.

On 35 same-device reruns (five each at all three Empty Kernel and Vector
Add sizes and at GEMM size 64), span MAE rose from 1.562 to 2.397 µs.
For Reduction, relative start MAE rose from 2.090 to 3.313 µs. We grouped
work-groups by ID modulo eight and compared each group's earliest clock
read relative to the launch's earliest read. We excluded the second
launch, which had only one work-group.

The AQL reuse profile transferred poorly to HIP Empty Kernel with a
synchronization after each launch. Across S2 and S4 with 8, 64 and 512
work-groups of 256 threads, MAE for the sum of three launch spans rose
from 0.180 to 3.982 µs. At eight work-groups on S2, hardware totaled
1.920 µs, the previous model 1.950 µs and queue history 5.970 µs.
None of these evaluations supplied fitting data.

#### Historical first-use fit

The following measurements and validation describe the previous model.

| HWS delay (ns) | XCD 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| First | 830 | 0 | 270 | 400 | 360 | 640 | 540 | 370 |
| Reuse | 560 | 0 | 305 | 275 | 360 | 380 | 335 | 340 |

**Original measurements.** On one MI300X in SPX/NPS1 mode, we ran an
eight-group HIP grid with 64 threads per group, one queue, a 1,680 MHz cap
and no Vector Add warmup. Six processes made one launch each and another
16 made five launches each, synchronizing after each launch. Each wave
wrote two 100 MHz clock samples to HBM and recorded the XCD ID after
the second read. We subtracted the earliest first sample in each launch
and took a median per XCD. The 64 subsequent launches supplied
the reuse row. The 22 first launches supplied the original first row
(`2000, 0, 215, 630, 605, 845, 770, 270` ns), used as the baseline below.
In the separate eight-stream probe, seven stream selections moved group 2
away from XCD 0. XCD 0 read its clock later than group 2 in all 112 first
launches across those selections. This motivated indexing delays by XCD.

**First launch fit.** Clearing the GPU clock log before dispatch changed
the observed first wave times. We measured Empty Kernel without that clear
or Vector Add warmup on HIP streams 2 and 4 of eight, in creation order.
Each stream ran grids of 8, 16, 64, 256 and 1,024 groups of 128 threads,
with five fresh processes per configuration and one launch per process.
The single-group control was excluded. The 1,680 MHz setting did not
guarantee a steady core clock. We used the `gpu_benchmarks` host program
at `c547b26840ed` and collector at `34b0d697cf55` with host-side logging
of queue order and wave records. MGPUSim `0b8ebae26b55` replayed the same
instrumented image (SHA-256 prefix `6a9aaff5faee`).

We inferred XCDs from the queue rule above. For each launch we subtracted
the earliest clock read from each wave's first read. We paired the hardware
median at each group and wave index with the corresponding simulated start.
For each XCD, we averaged hardware minus baseline simulation over its waves
within each configuration, then equally over the ten configurations.
We added these corrections to the original first row, subtracted the
smallest value and rounded to 10 ns. Both streams use the same delays.
Clock reads include instruction delivery and cannot isolate HWS latency.

**Validation.** A launch spans the earliest start to the latest end.
Against the median hardware span, the median error (longer span divided
by shorter span minus one) fell from 117.3% to 10.5% on the fit data.
Refitting with both streams of one grid size held out at a time gave
10.25% across the ten held-out predictions. Only 674 of 5,472 wave starts
in those predictions were within 2% of the reference span. No configuration
met that tolerance for every wave. We retain this comparison as a diagnostic.
The [wave-clock example](amd-wave-clock.md#compare-individual-waves) explains
why the per-wave bound was retired.

**Other small kernels.** We compared `d1664f07` and the fitted table with
XCD skew enabled. We used the same MI300X collector (`34b0d697cf55`)
without clearing the log and ran five fresh processes per configuration.
Both models replayed the same instrumented images as hardware, with
temporary source-to-image bindings for Jacobi2D, FDTD2D, Parboil Stencil
and SHOC Stencil2D. We tested 18 small configurations across those
applications and 14 Dispatch Variants configurations (seven variants at
both one and 16 launches), covering 577 launch positions per model.
First-launch error increased in all 32 configurations. Error in the sum
of launch spans increased in 28 of 32, including 17 of 18 application
cases. The median for those 18 rose from 8.11% to 17.26%. This sample
does not establish how the fit transfers to larger workloads.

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

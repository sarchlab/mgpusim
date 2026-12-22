# Work-group dispatch on CDNA

The GPU command processor (CP) admits launches and handles GPU-wide fences.
Each XCD has one hardware scheduler (HWS) component. It models queue
assignment, asynchronous compute engines (ACEs), and the work-group issue
limit of the shader processor input (SPI) together.

For a launch with ten work-groups on eight XCDs, the CP sends eight
partition requests. XCD 0 issues groups 0 and 8, XCD 1 issues groups 1
and 9, and the others issue one group each. The indices are relative to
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

The interval for a kernel starts at dispatcher handoff, after packet
fetch, code translation and cache control. A hardware kernel trace reports
individual intervals. The span from first dispatch to last completion also
includes gaps, so report it separately from their sum.

### MI300X launch timing

For MI300X workloads the CP tests for idle at that handoff. For example,
in a replay of the 128-thread, one-group agent/agent ABA sequence with
one final wait, packet B was ready 501 ns after the previous waves ended.
Those waves ran for 358 ns. The device was still inside the modeled warm
period of twice their duration. Translation and cache control took another
1,156 ns before dispatch, putting B outside that period. Packet prefetch
remains active. Another kernel in flight prevents an idle exit, and the
first workload dispatch follows the suite's clock warmer. MI355X and driver
copies retain the earlier test at admission.

Idle exit delays the first wave by 360 ns. After 17 µs since the last
waves the MI300X model uses 550 ns, the midpoint of the 460–640 ns
range recorded in [the platform configuration](../amd/samples/runner/timingconfig/cdna/builder.go).
The threshold and two levels approximate a range of observed delays.
The warm-period check still applies after a long gap.

The [HIP sequence reference](../gpu_perf_scripts/calibration/release/mi300x-empty-kernel-sequences.json.gz)
pairs agent/agent and system/system packets by grid, block size, sequence,
sync mode and position. Across the 1,224 pairs of up to 512 groups,
the system minus agent median is 722 ns with a wait after each kernel
and 601 ns with a final wait. The model uses a single 640 ns allowance
(1,075 cycles at 1,680 MHz) inside the interval. It delays the first
wave, so the dispatch floor still applies to the entire interval.

The HIP sweep varies both scopes together. The separate direct AQL
sweep holds acquire at system and shows little difference between agent
and system releases. We therefore use system acquire as a proxy for
the whole dispatch cost. This assumption does not identify which phase
pays it. Release still controls the private-L2 fence. The direct AQL
measurements also include a new queue with individual HSA completion
signals, which the runtime's queue-local sequence numbers do not reproduce.
In particular, the second dispatch in a direct final-wait sequence
takes 6.7–6.9 µs in the hardware traces. The model has no per-position
correction.

### Host event waits

[The original HIP timer](https://github.com/sarchlab/gpu_benchmarks/blob/7f2c5552a43b16ad95b90fed88e61f0c80c5236b/common_hip/bench_timing.h#L178-L183)
brackets each launch with events and
[waits on the stop event](https://github.com/sarchlab/gpu_benchmarks/blob/7f2c5552a43b16ad95b90fed88e61f0c80c5236b/common_hip/bench_timing.h#L88-L98).
Jacobi2D, FDTD2D, Parboil Stencil and the native SHOC Stencil2D path
use `EnqueueEventTimedKernel` for these launches. On MI300X the driver
holds subsequent submissions on that queue, including private uploads,
through completion and the host turnaround. Other queues can proceed.
Ordinary event markers remain zero-duration timestamps. The outstanding
wait and its wakeup survive checkpoints.

In the original MI300X v1.2 collection, 75 configurations of those four
applications have at least ten dispatches averaging at most 10 µs each.
Across seven repetitions, only 3 of 84,805 gaps between dispatches were
below 10 µs. Median gaps per configuration, summarized by their median
within each application, were 22.456 µs for Jacobi2D, 22.339 µs for
FDTD2D, 22.295 µs for Parboil and 22.192 µs for SHOC. Replaying Parboil
cases 3585 and 3588 with a draining marker gave a 3.09 µs gap from the
already modeled communication and control. The driver uses 19 µs for
the remaining host turnaround, outside the kernel interval. Platforms
with zero configured turnaround retain ordinary queued submission.

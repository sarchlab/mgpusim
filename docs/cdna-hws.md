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

| Observed SE | Active CUs | Local CU indices |
| --- | ---: | --- |
| 0 | 9 | 0–8 |
| 1 | 10 | 9–18 |
| 3 | 9 | 19–27 |
| 2 | 10 | 28–37 |

The probe starts at different positions. The model starts each queue
slot at SE 0 and CU 0 in each SE and keeps both cursors across launches.
It retains the logical XCD numbering and existing cache pairs. The table
defines a logical mapping only. The probe does not establish physical
cache sharing or how concurrent queues interact.

Each grid starts a fresh sweep of the local CUs. For a larger grid the
sweep repeats once all 38 CUs have been used. Within an SE, search from
its next CU, then try the remaining SEs in turn. Prefer unused CUs and
allow reuse if only previously visited CUs can accept the work-group.
If all are blocked, retry the same group without advancing either cursor.
Checkpoints preserve both cursors and the current sweep. Multiple sweeps
and contention are modeling assumptions beyond the measured grids.

MI355X and MI300X with a custom shader-array geometry retain the flat
cursor. Configured launch latency and issue rates stay the same. Different
CU reuse can change cache hits and simulated kernel times.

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

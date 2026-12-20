# MI300X global atomics

The MI300X builder enables a wave packet path in `amd/timing/scalaratomic`
for GLOBAL dword integer add, unsigned min, floating-point add and compare
and swap, together with coherent scalar dword loads, stores and decrement.
The MI300X builder uses a single packet width to configure
the service, CU window, directory and command processor. Setting
`WithAtomicPacketWidth(0)` selects the individual request path. In both
modes, conflicting coherent operations observe earlier updates.

## Scope

Both timing and emulation reject system-scope GLOBAL atomics. This
includes an explicit SC1 atomic on any GPU and a device-scope atomic
launched on a Unified GPU with multiple physical members. Even if the
grid fits on one member, the logical device spans all of them. The
driver carries this distinction through dispatch and work-group
checkpoints. Independent GPU launches, a one-member Unified GPU and
Unified Memory allocations alone do not require system scope.

The diagnostic occurs when execution reaches the atomic, before issuing
a memory request or changing its destination. Earlier instructions are
not rolled back. An unrelated atomic elsewhere in a code object does
not prevent a non-atomic launch. SC1 loads and stores remain supported.

## Ordering and publication

* A CU captures EXEC and the active addresses and operands at issue. Each
  posted instruction occupies one of 32 slots per wave. Posted replies may
  arrive out of order, but retire in order for partial wait counts. Returning
  operations and transitions to other vector memory paths drain preceding
  packets. Old values go to the lanes in the original mask.
* A coherent scalar dword instruction issues one operand regardless of
  EXEC. It counts toward LGKM only. Loads and GLC decrements return the
  old dword to an SGPR. Stores and posted decrements leave the source
  register intact.
* A shared service merges fills of the same process virtual sector. Packets
  normally execute in admission order, then lane order. Each update uses the
  buffered old dword, even for failed CAS. Arithmetic stays per lane,
  including floating-point rounding. SC1 pair requests may proceed on disjoint
  lines. A scalar poll reads a dirty dword from the buffer. For a clean
  dword, it fetches a fresh snapshot from memory, merging polls in flight
  and preserving dirty bytes. While a refresh holds the head of the queue,
  independent scalar packets can proceed. A packet must wait behind any
  earlier request from its wave, for its sector or for a vector operation.
  Initial fills retain FIFO ordering. Only polls request a refresh.
  MI300X enables this policy with `IndependentScalarSectors`. MI355X
  retains FIFO service across all sectors while a refresh is pending.
  A read-modify-write on a clean dword can miss an
  ordinary store that passed the CU interlock before reservation and
  reached memory after the last snapshot. A sector that was only read
  requires no writeback.
* Fills and masked writes pass through striped address translators, the
  shared L2 TLB and MALL. A conflicting individual request, a publish
  from an ordinary CU data path, buffer exhaustion, a release or a copy
  flush drains the buffer. The service waits for lower-memory write
  acknowledgments before dropping ownership. CP copy ranges are physical,
  so a ranged flush conservatively publishes the whole virtual buffer.
* The directory is a checkpointed resource shared with the CUs. A CU
  waits for publication before forwarding an overlapping ordinary request
  to its usual memory path. This preserves the existing limitation on
  mixing cached and ordered access. The service cannot invalidate a stale
  private copy within a kernel, snoop a previous dirty private store or
  detect different virtual addresses aliasing a physical word. Ordering
  covers a single GPU. A Publish acknowledgment ends admission for
  that tick. It grants no reservation against subsequent writers.
* The platform selects the individual path when multiple GPUs can migrate
  pages. Migration holds translations before the source frame flush.
  Flushing a virtual atomic buffer at that point could wait for a held
  translation whose release depends on that very flush. Individual
  requests keep the established per-lane memory path and avoid retained
  virtual sectors. A custom platform that allows pages to move between
  GPUs must also select width zero. This mode has no wave-packet timing
  calibration and provides no cross-GPU atomic ordering.

## Timing model and calibration

The service accounts for the maximum of per-CU issue bandwidth, address
conflicts and aggregate fabric demand. Replies also wait for real fills.
Service starts at admission. On MI300X, a coherent scalar dword also
waits for the first sector fill before reserving sector bandwidth.
A dependency on a dword advances its next
available cycle. A separate sector reservation limits concurrent access
to a packed line. The issue interval depends on the number of distinct
128-byte address regions and the maximum multiplicity of one word.

`WaveSpec` holds the empirical parameters in the MI300X builder. Issue,
word, line, return and posted latencies are in core cycles. Packet and
sector service costs are aggregate channel-cycles divided by the number
of memory channels. Returning packets interpolate from low traffic to
saturation using the outstanding queue depth. Repeated sharing of one
sector by more than two waves adds a one-time claim per participating
wave and a recurring shared-line cost. Posted packets model burst
capacity, sector pressure and finite combining space. The number of
active clients and sectors comes from live traffic. The active sector
count includes all lines buffered since the last publication, so a
drain can change the pressure regime.

The builder sets `PostedFloatPercent` to 125, a fitted FP32-to-integer
packet demand ratio for posted streams. The packed FP32 measurements
show a higher cost per packet at high concurrency. After scaling,
the service rounds up to the next whole channel-cycle. At an integer
cost of 37, this yields 47 cycles. Truncating 46.25 would yield 46. This is a modeling assumption. The builder separately
specifies queue admission capacity and the depth at which posted
pressure saturates. Named constants in the service describe the fitted
shape of the contention and replay curves. The response threshold
and packing test use dwords per sector, independent of issue latency.

A pending individual transaction does not reduce the fill bandwidth for
unrelated packets. An individual response ends the current response beat,
and an ordered request ends the current admission beat. No launch dimensions,
kernel identifiers or benchmark inputs are available to the service.

The atomic operations release data guides these parameters. Single-group
runs constrain latency and same-address conflicts. Multi-group runs
constrain the sparse and packed service rates and the transition to
saturation. These are effective costs inferred from end-to-end dispatch
times. The data does not uniquely identify hardware queue geometry, and
the calibration suite cannot by itself establish accuracy for mixed
traffic such as split-K reductions.

### Scalar service check

A separate MI300X test at 1680 MHz compared `s_atomic_dec glc`,
`s_load_dword glc` and a returning `global_atomic_add` of −1 with one
active lane. One 64-thread wave per workgroup issued one or eight
operations with a zero-count wait after each. Consecutive groups of
16 waves cycled over contiguous 64-byte sectors. Within each sector the
waves used one word or consecutive dwords. The test checked every final
word and the sum of returned values per address.

Each condition ran seven times after a 768 MiB vector-add warmer.
For each dispatch, take the span from the earliest start to the latest
end over all waves, using `s_memrealtime` calibrated against a long
rocprofv3 kernel interval. Subtract the one-operation median from the
eight-operation median. Divide the difference in core cycles by seven
and by the number of waves visiting the busiest sector.

For the simulation, the same gfx942 loop ran once per condition. Equal-size
scalar moves replaced the two timestamp reads and the XCC ID read. The
simulated span runs from the first start marker to the last end marker
at CU issue. All 48 runs checked final words and sums of returned values.
The marker timing is approximate. The table gives measured / simulated
core cycles per extra operation per wave on the busiest sector.

| Waves | Sectors | Dwords per sector | Scalar decrement | Scalar load | Vector add |
|---|---|---|---|---|---|
| 1152 | 1 | 16 | 15.94 / 15.99 | 33.72 / 17.99 | 15.92 / 17.99 |
| 1152 | 2 | 16 | 16.05 / 15.99 | 33.71 / 17.99 | 16.06 / 17.99 |
| 1152 | 4 | 16 | 26.29 / 26.99 | 33.68 / 17.99 | 26.35 / 17.99 |
| 1152 | 8 | 1 | 26.22 / 26.92 | 33.85 / 17.99 | 26.36 / 17.99 |
| 1152 | 8 | 16 | 26.35 / 26.99 | 33.83 / 17.99 | 26.28 / 17.99 |
| 1024 | 16 | 16 | 26.94 / 26.99 | 33.60 / 17.99 | 27.41 / 17.99 |
| 512 | 32 | 16 | 52.36 / 35.02 | 44.92 / 30.24 | 58.77 / 47.12 |
| 1 | 1 | 1 | 558.68 / 559.78 | 501.40 / 483.81 | 693.31 / 751.70 |

The two atomic paths track each other closely on hardware. Vector add
keeps its previous service model. At low contention the per-wave
dependency latency contributes more to this ratio. The 512-wave case
shows a limitation of the scalar latency fit. Its simulated decrement
and load slopes previously both measured 44.98 cycles. The current
model underestimates both at this intermediate degree of sharing.

### Aligned scalar decrement service on MI300X

A second sweep kept 1,152 waves and varied the base address and spacing
of the 64-byte sectors. With four consecutive sectors, the measured
cycles per extra operation per wave visiting the busiest sector were
26.29, 19.80, 16.07 and 19.79 as the first sector moved from offset
0 to 3 in a 256-byte region. Moving the base another four sectors gave
26.25, 19.80, 16.07 and 19.79. Four sectors at stride two cost about
16 cycles. The offsets matter even when the number of decrements to
each word stays fixed.

The MI300X preset reserves two resources for a scalar decrement. A sector
accepts one operation every 16 cycles. The four sectors in an aligned
256-byte region share 27 cycles per four operations. The region can
reserve issue bandwidth while a sector is filling. Updating the dword
requires both reservations and actual data. For equally busy sectors,
the longer reservation gives 16, 16, 20.25 and 27 cycles for one
through four active sectors in the busiest region. A poll of the same
dword also waits for the decrement reservation. The rates are empirical.
They do not identify a particular physical queue. With 64 widely
spaced sectors the model
misses additional contention on hardware.

Returning scalar decrements and coherent loads have separate latency
estimates. In one-wave tests the measured increment for a decrement
was 559 cycles and for a load it was about 454–501 cycles. The simulated
loop and wait add about 184 cycles beyond the packet return. The model
uses 375 and 300 cycles respectively. For a returning decrement, the
outbound half of the estimated round trip can overlap service.
The single-wave fit underestimates some multigroup polling latencies.
The split-K kernels also expose sensitivity to cold memory bandwidth
and instruction fetches. A comparison should include longer reductions
and output checks alongside short dispatch times.

The MI355X preset keeps its earlier packet ordering, sector service
and return timings. Independent scalar sectors, aligned-region
reservations and separate scalar return latencies are calibrated for
MI300X only.

For validation, use the original gfx942 code object, the measured
launches and the kernel dispatch start and end timestamps. Compare each
duration against its seven-run hardware median. Also fit time as a
function of operations per thread with a free intercept for each series,
using all three operation counts. Report absolute error divided by the
smaller of simulated and measured values for both comparisons.

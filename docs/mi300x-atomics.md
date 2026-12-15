# MI300X global atomics

The MI300X builder enables a wave packet path in `amd/timing/scalaratomic`
for GLOBAL dword integer add, unsigned min, floating-point add and compare
and swap. A zero packet width keeps the original individual request path.
The emulation and instruction decoding paths are unchanged.

## Ordering and publication

* A CU captures EXEC and the active addresses and operands at issue. Each
  posted instruction occupies one of 32 slots per wave. Posted replies may
  arrive out of order, but retire in order for partial wait counts. Returning
  operations and transitions to other vector memory paths drain preceding
  packets. Old values go to the lanes in the original mask.
* A shared service merges fills of the same process virtual sector. Packets
  execute in admission order, then lane order. Each update uses the actual
  old dword, including for failed CAS. Arithmetic stays per lane, including
  floating-point rounding. Scalar and SC1 pair requests may proceed on
  disjoint lines. Writers wait for all conflicting readers and writers.
* Fills and masked writes pass through striped address translators, the
  shared L2 TLB and MALL. A conflicting scalar or pair request, a publish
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
  covers a single GPU. Migration during a buffered operation has not been
  validated.

## Timing model and calibration

The service accounts for the maximum of per-CU issue bandwidth, address
conflicts and aggregate fabric demand. Replies also wait for real fills.
The service time begins at admission, allowing the data transfer and the
reservation to overlap. A dependency on a dword advances its next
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
active clients and sectors comes from live traffic. No launch dimensions,
kernel identifiers or benchmark inputs are available to the service.

The atomic operations release data guides these parameters. Single-group
runs constrain latency and same-address conflicts. Multi-group runs
constrain the sparse and packed service rates and the transition to
saturation. These are effective costs inferred from end-to-end dispatch
times. The data does not uniquely identify hardware queue geometry, and
the calibration suite cannot by itself establish accuracy for mixed
traffic such as split-K reductions.

For validation, use the original gfx942 code object, the measured
launches and the kernel dispatch start and end timestamps. Compare each
duration against its seven-run hardware median. Also fit time as a
function of operations per thread with a free intercept for each series,
using all three operation counts. Report absolute error divided by the
smaller of simulated and measured values for both comparisons.

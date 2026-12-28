# MI300X L2 selection and non-temporal loads

The default MI300X hierarchy has eight XCDs with 4 MiB of private L2
per XCD. Each XCD has 16 slices of 128 sets, 16 ways, and 128-byte lines.
A custom cache size or interleaving width keeps the earlier indexing rule.

## Address mapping

Count bits from zero in the physical byte address `A`. Each expression
uses parity. Terms beyond bit 63 are zero.

- Slice bit `i` uses bits `8+i+7k` for `i=0..3` and `k=0,1,...`. The two
  halves of a 256-byte pair therefore use the same slice.
- Set bit 0 uses bit 7 and bits `18+7k` for `k=0,1,...`.
- Set bits 1 through 6 start with bits 12 through 17. XOR in bits
  `20,21,19,22,23,24`, respectively. This rotates the first three bits
  of the first tag contribution. Subsequent groups use bits 26 through
  31, 33 through 38, and so on in increasing order.

Data requests and release invalidations use the same slice mapping.
The page walker also uses it for the low four destination bits, while
keeping the previous three XCD selection bits. MALL and HBM channel
selection remain unchanged. The combined mapping uses every set in every
slice of an aligned 4 MiB footprint. The regression test enumerates all
32,768 lines at multiple origins.

## Store acknowledgements across slice groups

On MI300X the model pairs shader engines 0 and 1 with local L2 slices
0–7 and engines 2 and 3 with slices 8–15. A store to the other group
has an extra 29 GPU cycles of round-trip transport, modeled entirely on
the response path. The store link selects the path from the responding
slice port. It performs no second lookup. The two FIFO paths release
one acknowledgement per cycle in order of arrival at the merge. A tie
favors the older, distant acknowledgement. Output backpressure stops
the pipeline. Incoming direct replies can wait at the merge while an
earlier distant acknowledgement leaves. The model retains the original
request throughput, L2 service, read path and host fallback. The MI355X
preset and custom geometries outside the measured layout omit this delay.

The estimate comes from AMD Thread Trace on one MI300X, with the
graphics clock limits set to 1680 MHz. One wave on CU 0 wrote a 512 KiB
region 64 times. Each burst ended with `s_waitcnt vmcnt(0)` after eight
1 KiB stores. We changed the CU mask on one queue and kept one allocation
per XCD experiment. On XCD 6 the mean wait in the first 256 KiB minus
the second was +28 cycles on SEs 0 and 1 and about -30 on SEs 2 and 3.
A 2 KiB shift reversed the sign. The same reversal occurred on XCD 4.

For each dispatch, group the waits by the last store's position relative
to the aligned allocation. XOR bits 11 and 18 of that byte offset with
the high bit of the local SE number. This tracks the two groups within
the footprint, including the shifted bursts that cross 256 KiB. Exclude
scan 1. Each group contributes 2,016 waits. The median of the ten
differences between group means on XCD 6 was 28.81 cycles. Rounding
gives the model parameter. Repeating on XCD 4 gave 29.72 cycles.

This is a hypothesis about effective transport. The traces do not
identify physical slices, the component causing the delay or its split
between request and reply. The simulator uses the full physical address
fold above. Unknown physical page bits can reverse the absolute phase
between hardware and simulation even with the same virtual alignment.
Overlapping store responses and queueing can also make the observed wait
difference smaller than the modeled transport difference.

## Service and retention

A vector L1 allocating read miss takes one set-port read turn. Coalesced
readers share it. A non-temporal load bypasses vector L1 allocation and
waits for the concurrent lower-level response and set turn. Its data
then traverses the existing response pipeline. Device-scope SC1 reads
continue to use the separate full-line path.

A non-temporal L2 miss first takes an empty way when available. It enters
at low priority. A subsequent hit promotes it normally. At MALL a
non-temporal read miss completes its fetch and bank access, then leaves
no resident copy unless a temporal access or write shared the fill.
The cache policies are opt-in Akita settings. Existing platform builders
that omit them retain ordinary insertion and retention.

## Evidence and limits

Use the `l2_index_probe` single-line and tiled controls together with
the fixed-VA placement sweep. At 128 bases, count repeated misses as
the payload miss count minus 4,096 distinct lines. The hardware counter
includes other traffic. Compare the fast/slow difference and report
the absolute times as well. An offset into the backing allocation does
not determine the physical address on hardware.

The mapping is a simulation hypothesis. Agreement on the median does
not imply agreement across allocations. Neither the routing equations
nor the replacement order are a vendor specification. ATAX and BiCG use
ordinary matrix loads, so improved timings there cannot validate the
non-temporal policy. Include original allocations when testing other
physical positions. Evaluate the 4 MiB vector pointer chase and temporal
strided reads independently.

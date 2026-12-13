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

# CDNA calibration mode

`-calibration-mode` selects empirical timing rules in an AMD timing
simulation. Release and manual preview tasks use it. A normal sample
run leaves both rules off. The choice is independent of the
[`calibration` build tag and wave-clock replay](amd-wave-clock.md).

| Timing command | XCD first and reuse delays | Instruction region delays |
| --- | --- | --- |
| `-timing -gpu=mi300x` | Off | Off |
| `-timing -gpu=mi300x -calibration-mode` | On | On |
| `-timing -gpu=mi355x` | Off | Off |
| `-timing -gpu=mi355x -calibration-mode` | Off | On |

Override either choice with `-mi300x-xcd-skew` (MI300X only) or
`-instruction-translation-probe`. Passing either flag alone enables
that rule. An explicit `=false` overrides the preset in either order.
For example, compare `-timing -gpu=mi300x -calibration-mode` with
`-timing -gpu=mi300x -calibration-mode -instruction-translation-probe=false`
to hold the [XCD profile](cdna-hws.md#experimental-xcd-readiness) fixed.
Neither flag enables a profiler pass or changes the measurement interval.

## Evidence for instruction region timing

We traced two calls to an FP32 hipBLASLt GEMM on MI300X with
`M = N = K = 64`. In this image the second of two adjacent scalar moves
needs an immediate at image offset `0x4000`. We varied the destination
of an earlier branch that immediately jumps back.

- On the first call, the delay between the two moves varied with image
  placement. When the earlier branch visited the target region, much of
  the extra wait moved to that branch.
- On the second call, moving the branch target from `0x4f00` to `0x5000`
  increased the gap between the moves for a 28 KiB mapping. Increasing
  the mapping to 32 KiB removed the step without changing the executed
  instructions.

These observations motivate a timing rule for the first use of a code
region. They do not identify a hardware page size, TLB organization or
page walk latency. MI355X uses the same fitted parameters pending
measurements on that device.

## Assumptions and limits

The model uses the largest aligned 64, 32, 16 or 4 KiB region containing
the requested block that fits in the mapped ELF extent rounded to 4 KiB.
With instruction region timing enabled, linked kernels preserve the ELF
page offset of the first uploaded byte, including any preceding `.rodata`.
Ordinary runs keep placing the upload at the entry symbol's page offset.
Wave-clock replay supplies its own instrumented image address in both modes.
Shared uploads and launches without compatible image geometry keep the
ordinary fetch path. The real address translation and cache accesses in
the simulator still run.

Within a work-group, waves share lookup progress. Each work-group starts
its own lookups, so even groups on the same CU can pay the same costs
again during a launch. The first region in each backing page incurs no
extra lookup time. A new region in the same page costs **100 CU cycles**.
The first lookup of a cold 32 KiB window
that is only partly covered by the image can add **635 CU cycles**.
These are fitted increments. Sequential execution can overlap a lookup
with instruction issue. A branch redirect cancels that head start.
The first block request into an unseen region waits until an instruction
needs the bytes, which can reduce read-ahead even with zero extra cycles.

Only the 32 KiB window history survives a dispatch. The dispatcher keeps
the last mapping for one process, code address, image offset and extent.
A different mapping, including an intervening copy kernel, can replace
it. A page invalidation that overlaps the image prevents reuse on the
next launch. Work-group sharing, redirect behavior and the lifetime of
these tags are modeling assumptions.

The probe can overestimate the fast first-call gap and increase tail
error on Instruction Page Chase. It does not reproduce the local peak
at the 512 B shift in Instruction Fetch Layout. No fixed penalty is
attached to that shift or to any particular opcode.

## Check the effective parameters

Akita saves the effective component settings at simulation termination.
Use the sample's SQLite recording to inspect them, including overrides.
Zero `page_bits` disables the probe. Zero first and reuse delays across
all XCDs disable the start profile.

```sql
SELECT json_extract(Spec, '$.instruction_translation') AS timing, count(*) AS cus
FROM akita$component_spec WHERE Type = 'cu.Spec' GROUP BY timing;

SELECT Name, json_extract(Spec, '$.first_delay_ns') AS first_ns,
       json_extract(Spec, '$.reuse_delay_ns') AS reuse_ns
FROM akita$component_spec WHERE Type = 'hws.Spec' ORDER BY Name;
```

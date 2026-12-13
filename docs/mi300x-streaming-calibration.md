# MI300X memory-level bandwidth calibration

## Single-CU read window at the MALL capacity boundary

For one workgroup of four waves reading with SC1 and burst 32,
reducing the vector L1 window to 352 members changes the 320 MiB
bandwidth error from +33.89% to -0.0021%. At 256 MiB it stays
at +0.76%. The baseline is `bccc3050` from #451.

| L1 read slots | 256 MiB GB/s | Error | 320 MiB GB/s | Error |
|---|---:|---:|---:|---:|
| Hardware | 106.7488 | | 79.8629 | |
| 512 | 107.5630 | +0.763% | 106.9293 | +33.891% |
| 384 | 107.5631 | +0.763% | 87.1211 | +9.088% |
| 352 | 107.5630 | +0.763% | 79.8612 | -0.002% |
| 320 | 107.5630 | +0.763% | 72.6011 | -10.002% |

Each bandwidth is two working sets divided by the difference between
the verified four-pass and two-pass dispatch durations. The hardware
uses the median of seven runs at each pass count. The table reports
signed symmetric error, 100 × (sim − hardware) / min(sim, hardware).

An aligned packed dwordx4 read uses two slots per 128-byte line. SC1
bypasses the L1 fill path, so reducing the 256 fill MSHRs alone would
leave this stream unchanged. In the 384-slot probe, cold traffic held
almost all 24 KiB of useful data in flight at about 87 GB/s. That
implies about 282 ns of residence and about 352 slots at the measured
79.86 GB/s. The 352-slot setting applies to all MI300X TA/TD reads.

At 352 slots, the simulator recorded over 99.99% MALL read hits at
256 MiB and 0.00% at 320 MiB in the final sweep of the four-pass
runs. Active L1 ticks averaged 308.1 and 352.0 members, respectively.
A full L1 blocked no admissions at 256 MiB and blocked 3,349,502
attempts at 320 MiB. Retries count separately. The ROB
never rejected a batch for lack of space. The probes saw
at most 13 L2 MSHRs per slice, 4 parent requests per MALL interface
and 8 MALL MSHRs per slice, well below their configured capacities of
512, 1,024 and 512. These observations use read-only counter overlays.

The window is fitted to two points. The physical queue location,
other access patterns and multi-CU behavior remain unverified.

## Earlier calibration in #451

This is an incomplete calibration against the 1680 MHz cap MI300X VF
reference. Across the experiments, 25 verified pairs cover
11 distinct points. On the timing code at `7f02407f`, 5 of
7 verified points have absolute bandwidth error below 10%. The other
1,073 points have no paired timing on that version. All 1,080 points
remain in scope. The table separates versions because different rate and
queue settings cannot share a score.

The original shared sweep was still running when the comparison was
made. As a rough cost estimate, take the median elapsed time per pass
for each working-set size from a snapshot of 419 completed runs.
Multiplying by six passes per point gives about 1,020 aggregate job
hours for a full 2,160-dispatch run. This is a resource estimate only.
The unresolved errors above the threshold preclude a passing result,
so the remaining sweep was deferred.

## Measurement

The [release reference](../gpu_perf_scripts/calibration/release/README.md#memory-level-bandwidth)
contains seven kernel durations per pass count. All 3,240 medians agree
with the supplied hardware table. Each row fixes operation, policy,
burst, workgroups and total working set. For a working set of W MiB,
one pass executes k = ceil(128 / W) complete sweeps. Use decimal TB/s.

```text
bandwidth = 2 * k * W * 1048576 / (median_ns_4 - median_ns_2) / 1000
error_pct = 100 * (simulated_bandwidth / hardware_bandwidth - 1)
```

Build the executable from the commit under test. In a separate output
directory per pass count, run the same configuration twice, setting
`-passes` to 2 and 4. For example, from the repository root on a native
build host, this runs one configuration in a new directory.

```sh
set -eu
work=$(mktemp -d)
go build -o "$work/mlb" ./amd/samples/memory_level_bandwidth
for passes in 2 4; do
    mkdir "$work/$passes"
    (
        cd "$work/$passes"
        GOMAXPROCS=2 "$work/mlb" -arch=cdna3 -gpu=mi300x -timing \
            -kernel-only-tracing -verify -disable-rtm \
            -report-kernel-dispatches -metric-file-name=timing \
            -operation=read -cache-policy=device_scope -burst=32 \
            -workgroups=304 -working-set-mib=2 -passes="$passes"
        sqlite3 timing.sqlite3 \
            'SELECT Kernel, (EndPS-StartPS)/1000.0 FROM mgpusim_kernel_dispatches'
    )
done
```

For the cluster, cross-build with `GOOS=linux GOARCH=arm64`. Some
experiments also used the local ARM64 Mac. Each run must exit successfully,
verify the data and guards, and record exactly one dispatch of the requested
symbol. The measurements use kernel time only. For a traffic probe add
`-report-cache-hit-rate`. The cache metrics include setup traffic.
The baseline column is the supplied partial sweep at the original model
(`ef481618` equivalent). A dash indicates an unavailable pair.

## Bandwidth by executable

| Commit | Operation | Policy | Burst | WG | MiB | HW TB/s | Base TB/s | Sim TB/s | Error |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| 7f02407f | read | default | 8 | 304 | 2 | 27.1065 | — | 27.5361 | +1.6% |
| 7f02407f | read | device_scope | 32 | 1 | 8 | 0.1075 | 0.0446 | 0.1076 | +0.1% |
| 7f02407f | read | device_scope | 32 | 304 | 2 | 20.4756 | 27.5429 | 17.6341 | -13.9% |
| 7f02407f | read | device_scope | 32 | 304 | 64 | 5.1307 | — | 5.4150 | +5.5% |
| 7f02407f | write | default | 32 | 64 | 4 | 3.2424 | — | 3.4419 | +6.2% |
| 7f02407f | write | device_scope | 32 | 8 | 2 | 0.6580 | — | 0.6966 | +5.9% |
| 7f02407f | write | device_scope | 32 | 304 | 2 | 4.5177 | 20.3332 | 3.9693 | -12.1% |
| c4a2025f | read | default | 32 | 304 | 2 | 27.2192 | — | 27.5395 | +1.2% |
| c4a2025f | read | device_scope | 8 | 1 | 8 | 0.0712 | — | 0.0840 | +17.9% |
| c4a2025f | read | device_scope | 32 | 304 | 2 | 20.4756 | 27.5429 | 17.6341 | -13.9% |
| c4a2025f | write | default | 32 | 32 | 4 | 1.6972 | 3.4420 | 1.7210 | +1.4% |
| 87be50b9 | read | default | 32 | 304 | 2 | 27.2192 | — | 27.5294 | +1.1% |
| 87be50b9 | write | default | 32 | 32 | 4 | 1.6972 | 3.4420 | 1.7210 | +1.4% |
| 87be50b9 | write | device_scope | 32 | 8 | 2 | 0.6580 | — | 0.8605 | +30.8% |
| 10782875 | read | device_scope | 32 | 304 | 2 | 20.4756 | 27.5429 | 18.2734 | -10.8% |
| 10782875 | write | default | 8 | 32 | 64 | 2.3502 | — | 1.5870 | -32.5% |
| 10782875 | write | device_scope | 32 | 304 | 2 | 4.5177 | 20.3332 | 3.6597 | -19.0% |
| 038a98ce | write | device_scope | 32 | 8 | 2 | 0.6580 | — | 0.8605 | +30.8% |
| 2be9a464 | read | device_scope | 8 | 1 | 8 | 0.0712 | — | 0.0919 | +29.0% |
| 2be9a464 | read | device_scope | 32 | 1 | 8 | 0.1075 | 0.0446 | 0.1076 | +0.1% |
| 2be9a464 | read | device_scope | 32 | 304 | 64 | 5.1307 | — | 5.4813 | +6.8% |
| 1257f60f | write | default | 32 | 32 | 4 | 1.6972 | 3.4420 | 1.7207 | +1.4% |
| bf362313 | read | device_scope | 32 | 304 | 2 | 20.4756 | 27.5429 | 26.5696 | +29.8% |
| dd38fcce | read | device_scope | 32 | 304 | 2 | 20.4756 | 27.5429 | 26.6828 | +30.3% |
| c9a1c582 | read | device_scope | 32 | 1 | 8 | 0.1075 | 0.0446 | 0.1076 | +0.1% |

## Mechanism experiments

* `c9a1c582` widened the vector read window from 128 members and 128 outstanding fills to 512 members and 256 fills. Two packed quad requests share a 128 B line. The old window covered 8 KiB of this stream, about 46 GB/s at 180 ns. The larger window leaves dependent bank latency intact.
* `dd38fcce` decoded gfx942 FLAT/GLOBAL SC1 (bit 25) and carried its dynamic instruction ID through the TA, ROB, AT and L1. SC1 bypasses L1 reuse and joins sectors within one load. At 304 WG, 2 MiB and burst 32, hardware sent 2,097,152 SC1 read requests to TCC versus 16,384 for default. The simulator recorded 2,097,152 L1 misses and as many merged reads with SC1.
* `bf362313` limited each L2 slice to one tag lookup per cycle. One 64 B beat per channel at effective rates of 700 and 580 MHz bounds MALL and HBM service at 5.73 and 4.75 TB/s respectively. The MALL uses channel-local set indexing. These rates model throughput. The reference does not measure independent clocks. The HBM approximation collapses the banks onto one pipelined lane per channel and changes bank contention.
* `1257f60f` shared one 64 B store beat per cycle between the two vector L1s of a shader array. The 32 WG launch uses 16 such links with an aggregate limit near 1.72 TB/s. This tests one possible explanation for the observed per-CU transition.
* `2be9a464` included MALL in cache reporting and made the hit-rate flag work alone. `c0612fd2` factored out checks for lint.
* `038a98ce` sent SC1 store bytes to both the private L2 and the shared path, requiring both acknowledgements. Akita v5.7.0 has no per-request clean update or no-allocate store in the writeback cache. Updating the private copy avoids stale local reads but can cause a second write at eviction or release. This is an experimental approximation with unvalidated cross-XCD coherence.
* `10782875` tested one L2 lookup per 1344 MHz effective service beat, or 22.02 TB/s across 128 slices. An 80-cycle bank keeps the previous 59.5 ns nominal delay.
* `87be50b9` gathered complete aligned 128 B overwrites from the same instruction before L2 allocation. Both vector and shared store ports still charge two 64 B beats. Partial sectors retain their dirty masks. A checkpoint test restores the second link beat.
* `8b3f3db1` registered each publication port with its owning XCD. The directory previously classified the extra path as an external writer and could request an unnecessary RDMA acquire. A release test checks sector deduplication.
* `c4a2025f` tests a 7/8 effective L2 service ratio after 4/5 produced 18.27 TB/s at 304 WG, 2 MiB. At 1470 MHz, 88 bank stages take 59.86 ns. This interpolation needs validation outside the fit point.
* `63c5c56f` extracted the per-array constructor for lint. Configuration and execution order are unchanged.
* `7f02407f` limits the shared publication queue to 80 packets per vector L1, estimated from about 90 GB/s per CU over a 110–120 ns service window at 128 B per complete store. The shared ACK returns the credit independently of the L2 reply. Before this limit, at 8 WG, 2 MiB, gathering cut MALL reads from 33,566 to 666 but left SC1 bandwidth 30.8% high.

## Independent checks and limitations

For two passes of device-scope writes with 8 workgroups, 2 MiB and
burst 32, hardware reported 4,194,304 TCP writes to TCC, 296 external
reads and 4,194,304 external writes. Default stores had only 32,768
external writes. On `038a98ce` the simulator recorded 33,566 MALL
reads and 4,227,462 writes. With full-line gathering at `87be50b9`
reads fell to 666 and the write count stayed the same. The excess
reads were consistent with fetching the old bytes of partially
overwritten lines. Bandwidth was still 30.8% high in both runs.
Hardware EA events and simulator MALL lookups occur at different taps.
A simulator L2 write transaction can now represent two hardware sectors.
The VF counters cannot independently measure MALL and HBM bandwidth.

For a single workgroup reading 8 MiB with SC1 on `2be9a464`, the two
burst lengths had exactly 4,063,280 MALL read hits each. L2 read misses
differed by 15. The long burst was within 0.1% while the short burst
was 29.0% fast. The kernel has a `vmcnt(0)` wait after each burst.
The supplied counters cover burst 32 only. The hit counts do not
determine the time at which the final request in a burst completes.

The default write at 32 workgroups, burst 8 and 64 MiB has pass medians
87,319, 165,820 and 280,040 ns. The prescribed 2-to-4 slope gives
2.350 TB/s. The 1-to-2 slope gives 1.710 TB/s. At 32 and 128 MiB the
prescribed slopes are 1.719 and 1.736 TB/s. The 64 MiB point requires
more than 2.115 TB/s to pass, above the 1.72 TB/s steady-state capacity
of the 16 active store links. Changing that capacity alone cannot fit all
three plateaus. No burst-8 counter or per-dispatch wave placement is
available to justify a different assignment for this point.

To check sensitivity, independently resample seven times with replacement
at each pass count. The probability that the median is at or below sorted
rank i is the probability of at least four successes in seven trials with
success probability i/7. Difference the cumulative probabilities and
enumerate all 49 combinations of median ranks. A nonpositive time
difference gives an unbounded upper bandwidth. At 64 MiB the central
95% of these resampled slopes spans 1.687–3.941 TB/s. On 109 of the
1,080 points the two empirical endpoints have disjoint 10% prediction
intervals. This measures sensitivity to repeats. It does not establish
impossibility for the fixed medians or remove any points from scoring.

### Counter comparisons

The table uses two passes and burst 32. Hardware `bypass_l1` is the
device-scope variant. Hardware hit rate is TCC_HIT / TCC_REQ. The two
simulated rates count direct L2 hits alone and then also include requests
merged into an outstanding miss. Both denominators include all reads and
writes at L2. The two definitions show how much merging can affect the
comparison. Neither assumes that the hardware classifies mergers in the
same way. Simulator metrics also count traffic outside the kernel.

| Operation | WG | MiB | Commit | TCC hit | L2 hit | Including merges | EA read / write | MALL read / write |
|---|---:|---:|---|---:|---:|---:|---:|---:|
| SC1 read | 1 | 8 | 7f02407f | 0.0018% | 0.0031% | 0.0103% | 2,097,231 / 16 | 4,194,646 / 296 |
| SC1 read | 304 | 2 | c4a2025f | 99.10% | 96.50% | 99.09% | 16,912 / 4,864 | 33,408 / 5,120 |
| Default read | 304 | 2 | c4a2025f | 39.10% | 9.51% | 26.22% | 16,904 / 4,864 | 33,408 / 5,120 |
| SC1 write | 8 | 2 | 7f02407f | 0.0034% | 99.19% | 99.20% | 296 / 4,194,304 | 666 / 4,227,462 |

A 128 B read from L2 becomes two 64 B MALL accesses. On the cold
8 MiB read, the number of simulated L2 misses was 2,097,341 compared
with 2,097,210 TCC misses. The read traffic is consistent with this
split. The small default read still has a different L2 request mix
even though the first-level fill count matches.

The SC1 write fit at 8 WG does not validate the allocation policy.
Of 4,194,624 hardware requests only 144 hit. Default stores on the same
footprint had 4,178,064 hits out of 4,194,600. This is consistent with
no allocation or a policy-specific miss classification for scoped
writes. A useful discriminating probe is a timed ordinary read of the
same lines after an SC1 overwrite, including partial-line and
mixed-policy sequences. A straight bypass can expose stale private data.
Akita's filtered invalidate discards dirty bytes. It cannot by itself
order earlier dirty evictions, update a masked subset and preserve
unrelated bytes. A general solution needs ordering at the private cache
and a clean update or a non-allocating path on a miss.

### Remaining timing errors

At 304 WG, 2 MiB, burst 32, the simulated SC1 read took 14,258.580
and 29,481.060 ns. Hardware took 15,796 and 28,906 ns. The simulated
slope is 15,222.480 ns against 13,110 ns, even though the two dispatch
errors have opposite signs. Repeating both simulations on Linux ARM64
without counters gave identical durations to the earlier mixed-host
pair. The 1344, 1470 and 1680 MHz experiments delivered 18.27, 17.63
and 26.57 TB/s, respectively. Changing the service period also changes
arbitration and alignment with the CU clock. A linear fit of a clock
to this slope is unreliable.

At 304 WG the 2 MiB SC1 store moved from 20.3332 to 3.9693 TB/s
against 4.5177 TB/s. It remains 12.1% slow. The 64 MiB SC1 read is
5.5% fast. Increasing the shared service rate for both directions risks
pushing that read out of tolerance. The 8 WG store is already 5.9%
fast. The next measurement should distinguish waiting for private
allocation from backpressure on the shared path. No new model run
above the 256 MiB MALL capacity was completed.

The 32 WG, 64 MiB short default write reached only 1.587 TB/s on
`10782875`. This predates full-line gathering. The fixed link limit
survives gathering because a full overwrite still occupies two beats.
The bound applies to sustained service. Dispatch startup and release
can affect a difference of two timings. Independent repeated runs with
the same clocks, per-XCD workgroup placement, and counter samples for
both bursts at both pass counts would help separate this effect from
a different shared-port topology. No size-specific adjustment was made.

## Verification

The timing code at `7f02407f` passed the build, architecture tests,
lint and 22 Ginkgo suites. The GCN3 and CDNA3 FIR tests restored
mid-flight into a fresh process and matched the uninterrupted final
checkpoint. These checks used Go 1.27 and the repo's generated mocks.

```sh
go build ./...
go test ./internal/architecture -count=1
golangci-lint run ./... --timeout=10m
ginkgo -r --skip-package=mccl,amd/tests/pagemigration --no-color \
    ./amd/insts ./amd/timing ./amd/samples/runner ./amd/samples/sample \
    ./amd/benchmarks/microbench/memorylevelbandwidth
```

## Regression checks

Verified the reference and each candidate against eight packed
dwordx4 wide-memory cases (reads and writes, 4 and 16 waves, 64 and 512
rounds), two sequential scans after H2D (4 and 64 KiB) and a single-lane
64 KiB vector pointer chase. Use only the timed launch after priming.
The 15-case set includes the original 11 cases and adds a scan and a
single-lane pointer chase each at 2 and 8 MiB. The base column
uses the unmodified simulator at `ef481618`. Compare dispatch time,
so a negative error denotes a faster simulated kernel.

| Commit | Base within 10% | Time within 10% | Max change vs base | Worst case | Base error | New error |
|---|---:|---:|---:|---:|---:|---:|
| 10782875 | 8/11 | 8/11 | 1.58% | 1400486 | -24.7% | -23.6% |
| 87be50b9 | 8/11 | 8/11 | 1.47% | 1400486 | -24.7% | -24.1% |
| 63c5c56f | 8/11 | 8/11 | 1.58% | 1400486 | -24.7% | -24.1% |
| 7f02407f | 8/11 | 8/11 | 1.58% | 1400486 | -24.7% | -24.1% |
| 7f02407f | 12/15 | 12/15 | 1.58% | 1400486 | -24.7% | -24.1% |

This sample does not cover HBM-sized working sets, bank conflicts, mixed
policy handoffs or the complete release calibration suite. The current
model should remain experimental until those risks and the missing
timing pairs are resolved.

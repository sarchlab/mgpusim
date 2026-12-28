# MI300X instruction issue

The MI300X preset enables `cu.Spec.IssueTiming` through
`shaderarray.Builder.WithIssueTiming`. Its zero value preserves the previous
issue policy. Other presets keep that value. The new rules affect issue
eligibility and arbitration. They leave the emulator, ISA decoder, register
contents, instruction count and dispatch timing boundaries unchanged.

## Kernel entry and instruction fetch

The MI300X timing preset assumes firmware support for
[preloaded kernel arguments](https://llvm.org/docs/AMDGPUUsage.html#preloaded-kernel-arguments).
In an MI300X thread trace of six hipBLASLt kernels at a 1680 MHz clock
limit, all 2,560 sampled waves started at the instruction 256 bytes past
the entry symbol. Each gfx942 descriptor requested eleven dwords after
the two user SGPRs for the kernarg pointer.

For that register layout, the runtime copies the descriptor's requested
dword range from the finalized launch segment, including any zero-filled
implicit arguments. The copy travels with the simulated dispatch. The
64-byte AQL packet and the code image are unchanged. The model assumes
that a supported nonzero request denotes the ABI's 256-byte
compatibility prologue. The CU initializes those SGPRs and skips the
prologue without inspecting its instructions. A missing or
incomplete range, an unsupported layout, other device presets and the
functional emulator retain the software entry path.

A shared instruction cache can return a hit while an unrelated miss is
outstanding. For example, the observed interval from a scalar store to
the first device-scope vector load spanned 100–132 cycles across 208
sampled consumer waves of one reduction. A shared FIFO delayed some
waves for hundreds of extra cycles behind misses in other streams.
MI300X orders replies at the CU, separately for each wave and branch
redirect. Replies for an obsolete path drain without changing the new
instruction buffer. A cache hit still takes 16 cycles including the
direct connection. MI355X keeps the shared instruction reorder buffer.

MI300X estimates concurrent access to each read-ahead page from its
outstanding demand blocks. Each wave has two blocks. Three outstanding
blocks on a page therefore suggest at least two concurrent fetch streams.
The cache stops issuing read-ahead when a 4 KiB page has ten fills
in flight per estimated stream. Demand reads take priority and can
exceed that page limit.

Across pages, requests starting in the same 16-line group of page
offsets share a window of 13 outstanding lines per estimated stream.
For example, a demand for line 15 and its read-ahead through line 31
use the same window as a demand for line 0 on another page. New fills
triggered at line 16 use a different window. A demand joining an existing
fill keeps the original window. The busiest page sets the stream count,
so a redirect alone grants no extra capacity. The 16-line read-ahead
distance, page boundary and issue width stay unchanged.

This grouping uses the existing read-ahead distance to approximate
contention. The timings leave the physical organization and capacity
unknown. Using one window for every offset slowed seven previously
accurate page chase cases enough to exceed 10% error. Grouping by the
starting offset kept all 82 previously accurate cases below 10%.
Across 80 MI300X instruction fetch interference cases, the mean of
`abs(sim - hardware) / min(sim, hardware)` for dispatch duration fell
from 10.35% to 2.69%. The model still underestimates
the cold versus hot difference for long probes. At 192–512 iterations
the mean difference was +0.53 µs on hardware and −0.22 µs in simulation.

Redirects can leave old requests pending, and identical sequential
streams can share most of their lines. In code-fetch checks with 2,048–8,192
instructions and 64–1,024 threads, extra concurrency sometimes made
multi-wave sequential code too fast. The post-warmer hardware times
also varied substantially across launches.

## Eligibility

Each wave records absolute deadlines in `WaveState.Issue`. The CU schedules a
wake-up if an otherwise ready instruction has to wait. Deadlines overlap
one another and independent issue. The longest applicable deadline wins.
The existing scalar-result-to-SCC-branch delay still applies independently.

| Event | Earliest issue in the same wave | Cycles |
| --- | --- | ---: |
| VALU produces a scalar result | Scalar ALU | 20 |
| VALU produces a scalar result | VCC or EXEC conditional branch | 24 |
| Scalar ALU | Vector memory instruction | 8 |
| Scalar ALU writes EXEC | EXEC conditional branch | 8 |
| VCC or EXEC branch falls through | Instruction in the next fetch block | 20 |
| Native DS or vector load reports a result | Instruction after a zero-count wait for that path | 12 |

The scalar-result rule covers explicit SGPR outputs, implicit VCC writes
and carry outputs. It applies across register numbers. A VALU writing a
VGPR can still issue on the next SIMD turn. A mask branch can use the
remaining instructions in its current block on fallthrough. A taken branch
clears the fallthrough deadline and uses the normal redirect path.

The scalar-to-vector-memory distance is measured from the last scalar ALU
issue in the same wave. A following `s_nop 0` occupies the intervening
SIMD turn without renewing the deadline. A memory operation in another
wave remains eligible. The distance also applies when the memory operation
does not consume the scalar result.

On MI300X, AMD Thread Trace recorded 20 single-wave dispatches with
eight bursts of eight global dwordx4 loads or stores each. Each row below
covers 112 adjacent loads and 112 adjacent stores within bursts. The
interval is between successful issues, using the trace time plus stall.
M denotes an independent `s_mov_b32` and N denotes `s_nop 0`.

| Four intervening instructions | Load to load (cycles) | Store to store (cycles) |
| --- | ---: | ---: |
| M M M N | 20 | 20 |
| N M M M | 24 | 24 |
| M N N N | 20 | 20 |
| N N N M | 24 | 24 |
| ADD, ADDC, CMP, CSELECT advancing a 1 KiB address | 24 | 24 |

The address update and both sequences ending in a move left eight cycles
from the last scalar ALU issue to the next memory issue. These traces
motivate a same-wave eligibility rule. They do not identify the physical
cause or establish the distance for all scalar and vector memory opcodes.
The rule alone leaves a throughput gap for four waves reading in parallel.

For a native DS read, the notice is its LDS return. For a vector load, it
is the [vector read notification](mi300x-vector-memory.md). The delay
starts at notification, so intervening work can hide it. A wait arriving
after the deadline adds no delay. Neither outstanding counts nor the
time when data is written back change. Stores, scalar loads and shared
FLAT use their existing completion timing. The shared FLAT model was
already calibrated on a dependent read/update/write loop. Charging a
further delay to every stalled wait counted that cost twice.

`mi300x.MakeBuilder().WithReadResumption(0, 0)` disables the delay and
the temporary priority window without changing the cache return path.
With four waves reading 64 non-temporal lines each across two or four
sets, the direct response costs about 304 cycles per round. Resuming
issue adds 12 cycles and the NT return pipeline adds another 12. The
default therefore takes about 328 cycles, compared with 307 and 303
on hardware for one- and two-line strides. When all lines use one set,
its two-cycle service interval dominates at 512 cycles per round.

## Arbitration

With `AsymmetricVALU`, the oldest eligible wave on the served SIMD wins
the general VALU slot. A younger wave can fill the other slot with a
two-vector-source fast operation, a compact 32-bit integer add, subtract,
bitwise AND, OR or XOR, or a 32-bit move. A compact vector comparison
can fill it following a scalar broadcast. A shift by an inline amount
and a read from a lane require the general slot. The second slot cannot
promote an ineligible operation or displace the first. It remains open
to a later eligible wave.

A wave resuming after a vector load wait receives temporary priority
on its own SIMD for 64 cycles. This corresponds to 16 four-cycle issue
turns, the number of single-dword instructions in the preset's 64-byte
buffer. The priority window is a scheduler approximation. Its exact
length has limited evidence. Waves within a class retain age order.
The separate fair vector-memory arbiter still governs vector-memory
admission. Only the ordering of the candidates for the current turn
changes. Pool membership and order remain intact.

### Store selection at the texture address input

On MI300X, `TextureSpec.OldestStoreFirst` applies when the vector memory
decoder hands a store to the texture address (TA) input. The queue head
selects the SIMD. Among that SIMD's stores in the leading run of ordinary
GLOBAL stores, the earliest resident wave wins. A wave still preparing
its next instruction has no claim on the grant. All other entries retain
their relative order. A blocked input leaves the queue intact. Loads,
atomics, other address spaces and coherent or SC1 operations end the run.
This rule leaves SIMD assignment, issue eligibility and L2 timing unchanged.

The evidence comes from MI300X thread traces of one workgroup running
`memory_level_bandwidth` with 5, 6 or 7 waves. Each wave swept its own
512 KiB range 64 times using default-scope `global_store_dwordx4`, with
16 stores per burst and a zero-count VMEM wait. We compared waves that
occupied slots 0 and 1 of one SIMD, starting after every wave had entered
its second sweep and ending at the earliest final payload store.

For each store issue, we looked at the other slot's next store. We left
out cases where that next store would start a burst. As a proxy for
eligibility, we required that at least eight cycles had elapsed since
the other wave issued its address-selecting `s_cselect_b64`.

| Waves | Slot 0 issued while slot 1 met the proxy | Slot 1 issued while slot 0 met the proxy |
| ---: | ---: | ---: |
| 5 | 20,478 / 20,488 | 0 / 1,678 |
| 6 | 37,944 / 38,089 | 0 / 4,365 |
| 7 | 55,641 / 55,932 | 0 / 2,244 |

The trace exposes instruction times and slot IDs. It does not expose the
ready signal or the arbitration circuit. The simulation uses wave pool
insertion order as a proxy for slot priority. It does not assign physical
slot numbers. Applying this order to larger pools and other GLOBAL store
widths is an extrapolation from the two-slot traces.

## Evidence and limits

The [instruction sequence benchmark](../amd/samples/instruction_sequence/README.md)
runs one aligned loop in one workgroup. It varies producer, consumer,
register choice, intervening instructions and wave count. Each iteration
includes a vector checksum update, scalar decrement, scalar compare and
loop branch. The hardware reference is the median of seven verified
rocprofv3 kernel traces with vector-add warmup and both GFX limits set to
1,680 MHz. The configured speed is used only to express observed times
as approximate cycle counts.

* With one or four waves, both register choices of compare-to-SALU and
  readfirstlane-to-SALU show about 64 cycles per iteration through four
  intervening vector instructions. The previous model gave 48 plus four
  cycles per intervening instruction. A register-specific dependency alone
  cannot explain the independent controls.
* A never-taken mask branch at dword 5 or 6 of a 32-byte block leaves
  three or two issue turns before the next block. A five-turn crossing
  deadline exposes two or three extra turns. This explains the steps
  shared by VCC and EXEC branch loops at different instruction counts.
* With 16 waves the VALU-to-VALU loop takes about 44, 48, 104, 112,
  120, 152, 312 and 1,100 cycles at gaps 0, 1, 2, 3, 4, 8, 16 and 64.
  Its fillers are shifts by an inline amount. Other instruction pairs
  use two-vector-source adds. Identical slots or a limit based only on
  the number of vector register sources miss this difference.
* A scalar broadcast and comparison sharing a turn explains the short
  16-wave compare-to-SALU plateau. Giving every compact comparison the
  second slot makes the longer mixed loops too fast. The slot restrictions
  are inferred from issue throughput. The experiments do not identify a
  physical port layout.
* The read-resume interval is a common fit across DS and vector-load
  sweeps. Long runs of arithmetic separated by vector loads also expose
  competition between waves. Permanent memory-first ordering starves
  other work. The bounded priority rule is a hypothesis about how the
  competition clears, with the largest effect on the long-gap VMEM case.

For accuracy comparisons use the original dispatch duration at each
iteration count, including launch, fill and drain. Report
`abs(sim - hardware) / min(sim, hardware)` separately per point. A fit to
the three iteration counts is useful for diagnosis. It can hide excursions
in individual medians. Hardware repetitions vary even with the same
configured clock limits. Calibration on these curves does not establish
that all instruction combinations or physical scheduling details are
correct.

# MI300X instruction issue

The CDNA presets enable `cu.Spec.IssueTiming` through
`shaderarray.Builder.WithIssueTiming`. Its zero value preserves the previous
issue policy. The rules affect issue eligibility and arbitration. They leave
the emulator, ISA decoder, register contents, instruction count and dispatch
timing boundaries unchanged.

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

### CDNA instruction fills

Both CDNA presets let one demand and its 16 read-ahead lines fit within
a 4 KiB page's fill window. Once there are 17 outstanding lines on that
page, further speculative reads wait. Demand reads take priority and
can exceed the limit. A redirect to another page can use that page's
own window even when it targets the same offset. Overlapping waves
can share a fetch without increasing the window.

The CDNA private L2 in `amd/timing/l2cache` can start returning an
instruction line when the bank accepts the fill. Every request merged
on the miss must be a read from the same local instruction translator.
During assembly the CDNA builder registers each translator's
`L1IAT.Ports.Bottom` and each L2 slice's bottom port with their XCD
in the directory. Forwarding requires both ports on the same XCD.
The response queue must also have space. Data traffic, writes and
multi-source fills follow the ordinary path through the bank before
replying. The early path uses the same bank capacity and holds the way
locked until the installation completes. The response and installation
have separate lifetimes, so maintenance and checkpoint recovery can
still see an installation after its last reader has retired.

These rules are timing hypotheses inferred from MI300X. In the
MI300X instruction page chase and sequential code fetch sweeps,
the previous window shared across equal offset groups on different
pages delayed redirects and limited long instruction streams.
Allowing more overlap improved the typical error in both sweeps.
Short streams of 256 or 512 FMA instructions can now finish too early.
An instruction line requested by two translators still waits for bank
installation, leaving the long first-call gap after a move in the
hipBLASLt GEMM trace unexplained. The measurements do not identify
a physical 17-entry buffer or prove how hardware forwards a fill.

MI355X shares this policy by assumption. The MI300X baseline takes the
median wave-clock span across five fresh processes with vector-add warmup
disabled. The [legacy MI355X baseline](../gpu_perf_scripts/calibration/mi355x/README.md)
takes the median `rocprofv3` dispatch duration across seven runs with
vector-add warmup enabled. Against that reference, the shared policy
increases error in 30 of 52 Code Fetch cases, including all 13 single-pass
cases. Median error rises from 4.32% to 9.25% and P90 from 17.06% to
45.92%, using the longer time divided by the shorter time minus one.
This comparison is diagnostic only. Testing whether MI355X needs a
different policy awaits measurements with the same timing and warmup
protocol as MI300X.

## Eligibility

Each wave records absolute deadlines in `WaveState.Issue`. The CU schedules a
wake-up if an otherwise ready instruction has to wait. Deadlines overlap
one another and independent issue. The longest applicable deadline wins.
The existing scalar-result-to-SCC-branch delay still applies independently.

The table gives the MI300X defaults.

| Event | Earliest issue in the same wave | Cycles |
| --- | --- | ---: |
| VOP1 `v_rcp_iflag_f32` or `v_rcp_f64` | Any instruction | 16 |
| `s_memrealtime` | Instruction after `s_waitcnt lgkmcnt(0)` | 40 |
| VALU produces a scalar result | Scalar ALU | 20 |
| VALU produces a scalar result | VCC or EXEC conditional branch | 24 |
| Scalar ALU | Vector memory instruction | 8 |
| Scalar ALU writes EXEC | EXEC conditional branch | 8 |
| VCC or EXEC branch falls through | Instruction in the next fetch block | 20 |
| Native DS or vector load reports a result | Instruction after a zero-count wait for that path | 12 |

MI300X AMD Thread Trace showed a minimum of 16 cycles between either
of these VOP1 reciprocal instructions and an independent vector
conversion. The previous model issued the pair four cycles apart.
Inserting an independent `s_mov_b32`, `v_mov_b32`, `s_nop 0` or taken
`s_branch` immediately after the reciprocal gave the same 16-cycle
minimum to the inserted instruction. With a scalar move followed by
a vector move, the two issued at offsets of 16 and 20 cycles. An
ordinary vector move followed by a scalar move typically took four
cycles between issues.

`ReciprocalIssueCycles` sets the earliest time that wave can issue
again. It shares the existing resume deadline without granting the
wave load-resume priority. Other waves remain eligible and the register
scoreboard keeps its usual latency. The model assumes the same minimum
for untested successors and for MI355X, which was not measured.
The traces do not establish result latency or throughput across waves.
The long gap between the two scalar moves in the GEMM trace remains
unexplained.

MI300X traces showed a 40-cycle interval from `s_memrealtime` to
the instruction after an immediate `s_waitcnt lgkmcnt(0)` in 780
sampled waves. In separate controls the median stayed at 40 cycles
with four or eight independent NOPs before the wait. Nine, ten and
twelve NOPs gave 44, 48 and 56 cycles. Independent scalar moves
gave the same medians as the corresponding NOPs. Without a wait,
the instruction following one NOP issued eight cycles after the
clock read.

One clock read followed by `s_waitcnt lgkmcnt(1)` allowed the next
issue after eight cycles. With two reads four cycles apart, the
same partial wait allowed issue at cycle 40 or later from the first
read. A full drain took at least 44 cycles and often took 48.

Each read contributes one pending LGKM count in the issuing wave
for `RealtimeWaitCycles` cycles from issue. A wait checks the sum
of pending clocks and ordinary LGKM operations. Either kind of
completion can satisfy a partial wait. Independent work overlaps
the delay and the scalar unit still samples the 100 MHz counter at
execution. This models the minimum intervals. Contention between
clock reads and the observed longer intervals remain unmodeled.
Applying the same timing to MI355X is an unmeasured assumption.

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

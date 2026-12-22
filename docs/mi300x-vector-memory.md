# MI300X vector memory

A timing CU shares one texture address (TA) pipeline and one texture data
(TD) pipeline across its SIMD units. The MI300X builder sets both pipelines to 25 cycles, with up to four memory
requests per batch and 16 dword VGPR writes per CU per cycle.
`WithTexture` configures the grouped path.

1. The TA divides a wave into four 16-lane slices. Uniform or naturally
   contiguous addresses within a slice coalesce together. Other addresses
   coalesce within the four lane groups `i, i+4, i+8, i+12` of that slice.
   MI300X issues those groups in descending order of `i`, starting at 3
   (`DescendingGroups`).
   For an ordinary temporal dword load, a line can still contain a contiguous
   run within that slice. When all its active lanes request complete dwords
   with a common value of `lineOffset - 4 * lane`, the last group touching
   that line sends one request for the run. For example, two eight-lane
   rows in separate lines need two requests in one TA batch. Groups with
   no remaining requests do not enter TA. Sharing is local to one slice
   of one instruction. Stores, SC1 and non-temporal accesses retain their
   original groups.
   A load or store of two to four dwords per lane does neither. It issues its
   lanes four at a time, lanes `4i` to `4i+3`, also when they are contiguous:
   16 batches for a full wave (see [Wide accesses](#wide-accesses)).
   One member covers one configured cache block. Each batch fits the ROB
   entrance width. All entries and any active fallback in the CU address mapper
   must route to the same batching ROB, which preserves issue order.
2. One batch enters TA each cycle. The next wave can start once the previous
   wave has supplied its last batch. The batch leaving the last TA stage is
   offered to the ROB from an exit latch, so the stages behind it advance on
   that edge and a full TA admits a batch every cycle. TA offers nothing else
   until the ROB input port has accepted the batch. On that edge TA reserves
   the return slots and starts TD accounting. Insufficient return slots hold
   the batch in the last stage.
3. The vector ROB forwards the complete batch to the vector address translator
   (AT). The ROB input and output each buffer two request batches. In each cycle the AT selects one line per bank from one batch, using
   the virtual line number modulo four. Within that round, members with the
   same PID and 4 KiB region share a request to the vector L1 TLB. For system
   pages smaller than 4 KiB, each system page forms a separate region.
   The AT sends a physical cache access for each member at its own offset
   within the translated system page. Once L1 supplies a line, the return
   interface serves the dwords selected by the active lanes. The default
   timing hypothesis uses eight banks indexed by physical dword address
   modulo eight. Each bank serves one distinct dword per CU cycle, shared
   across batches and waves. Lanes reading the same word of a line in a
   batch share that access. After shared-bank service, a read batch needs
   five more cycles per additional word at its busiest (physical tag bank,
   dword address modulo 16) position. This models batch assembly latency
   without reserving the shared bank ports for that extra time. A quad of a
   wide load does not use the dword banks or the replay; it returns as
   described under [Wide accesses](#wide-accesses). The ROB retires completed
   batches in CU issue order.
4. One complete reply batch enters TD each cycle. A ready read remains at the
   exit until all its lane/register destinations have consumed writeback slots.
   Unaligned values are assembled from the returned blocks. TD retires at most
   one batch per CU cycle. The last batch decrements the wave's memory counters
   and completes the instruction. A store sends a single reply through TD: the
   acknowledgements of its earlier batches only return their slots, and the
   acknowledgement of its last batch traverses TD and completes the
   instruction without consuming VGPR slots.

On CDNA3, `s_waitcnt` uses a six-bit vector memory threshold. Bits 15–14
of the immediate supply its upper two bits and bits 3–0 supply its lower
four bits. Bits 11–8 hold the independent LGKM threshold. For example,
`0xbf8c8f71` lets the wave proceed with up to 33 outstanding vector
instructions. This matters when a kernel prefetches the next tile while
using the current tile. See the [MI300 ISA, S_WAITCNT](https://www.amd.com/content/dam/amd/en/documents/instinct-tech-docs/instruction-set-architectures/amd-instinct-mi300-cdna3-instruction-set-architecture.pdf).

For a load, the scheduler also models when a zero vector count becomes
visible to `s_waitcnt vmcnt(0)`. A single load's completion time is the latest
of its last read handoff plus 76 cycles, first read batch writeback plus 24
cycles, and last read batch writeback plus `4 + floor(1.5 × (depth − 1))`
cycles. Here `depth` is the largest number of distinct dwords at one of 16
dword positions within a SIMD16 slice. Broadcasts count once. Reads completing
before a pending CU notification may share that notification. Each wave waits
for its latest read notification. Register writes and the TD busy counter still
end at writeback. A zero-count wait sees a store 24 cycles after its
reply leaves TD. Nonzero count waits follow the existing counters.
The completion, replay, and writeback timing are empirical fits to temporal
strided access and vector pointer chasing on MI300X.

Wavefronts waiting to issue a vector memory instruction are served
least-recently-served first, each on its own SIMD's issue turn. When the path is
saturated every wave of a work-group therefore gets the same share of it.

MI300X uses 128-byte blocks for vector requests and L2, and 64-byte lines for
instruction fetch, scalar reads and MALL. A full wave of dword loads at stride
8 B generates 16 block requests in 16 batches. At strides 128 B and 160 B
the wave generates 64 requests in 16 batches.
For a page-aligned wave these two strides produce 64 and 24 L1 TLB queries,
respectively. Both MI300X vector paths model 32 fully associative L1 TLB
entries with the system page size (2 MiB by default). Repeated queries for
the same resident page hit this TLB. See [Vector TLB misses](#vector-tlb-misses)
for outstanding translations. The cache handles physical data accesses
with modulo set indexing and a 13-cycle bank latency on the TA/TD path.
The virtual tag-bank arbitration cost has already been paid at the AT.

The streaming calibration uses one tag lookup per L2 slice per service
beat. The effective rate is 1470 MHz. The data bank takes 88 of these
cycles per visit, about 60 ns as in the earlier 100-cycle model at
1680 MHz. Read hits traverse the bank. On a clean read miss, L2 sends
the fetch directly to the lower cache. The returning line traverses the
same L2 bank pipeline before the waiting readers receive their data.
A dirty victim requires another bank visit for eviction. The L2
calibration therefore also affects dependent reads served by MALL or HBM.

On the TA/TD path, each CU's vector L1 admits 352 read members. The
256 fill MSHRs are separate. A packed dwordx4 stream can have 22 KiB
in these slots. Each four-lane quad occupies one slot until L1 sends
its reply, even if two quads share a single 128-byte request to L2.
The CU and vector ROB each retain their 512-member limit.

For gfx942 vector loads and stores, SC1 is the high bit of the scope.
`SC[1:0]=10` denotes device scope and `11` denotes system scope.
The decoder calls the low bit `GlobalLevelCoherent` for both MUBUF and
FLAT/GLOBAL. The [MI300 ISA, Tables 48 and 49](https://www.amd.com/content/dam/amd/en/documents/instinct-tech-docs/instruction-set-architectures/amd-instinct-mi300-cdna3-instruction-set-architecture.pdf#page=82)
lists the same L2 bypass policy for both scopes on a multi-L2 GPU.
It specifies no return queue depths.

On MI300X, a device-scope read quad uses the ordinary limits when
four consecutive lanes each read four dwords in order from one aligned
64-byte region. TA checks the actual requested bytes before splitting
the quad into batches. It retains the SC1 tag and counts the batch
against the same occupied return slots as other operations.
For all system-scope reads and other device-scope reads through TA,
the complete batch must fit within 128 occupied slots, including
earlier operations. This corresponds to eight waves of packed
`buffer_load_dwordx2` (MUBUF) reads at four lanes per member. Stores
and ordinary loads retain their previous limits. Aligned device-scope
`global_load_dwordx2` uses the ordered service, which bypasses the
texture path. MI355X does not enable the 128-slot limit.

The 128-slot limit estimates pressure on overlapping reads. In a
[split-K reduction](https://github.com/sarchlab/mgpusim/pull/507),
the median time to issue 36 system-scope `buffer_load_dwordx2`
instructions (`sc0 sc1`) in four bursts was 3,684 cycles. The
unrestricted simulation took about 3,000 cycles and the 128-slot limit
raised it to 5,040. The limit can overestimate contention in individual
bursts. The trace constrains overlap but does not measure a physical
buffer size.

The [streaming measurements](mi300x-streaming-calibration.md#single-cu-read-window-at-the-mall-capacity-boundary)
show much greater overlap for full device-scope `global_load_dwordx4`
quads (`sc1` alone). In a v5.8.0 comparison with one workgroup, four
waves, burst 32 and one pass, the 8 MiB SC1 read took 1.280 ms on
hardware. With the extra 128-slot
limit it took 3.473 ms in simulation. Removing only that limit gave
1.278 ms. At 2 MiB, the corresponding times were 1.258, 1.482 and
1.258 ms. The ordinary read and SC1 write controls at 8 MiB were
unchanged. The two experiments differ in scope, instruction family
and access width. They do not isolate the effects of these variables,
alignment or lane masks. The model therefore relaxes admission only
for full, aligned device-scope quads.

On the grouped path a gfx942 FLAT/GLOBAL load with SC1 bypasses L1
reuse. Quads of that same dynamic instruction can share a pending line
request. An SC1 store updates the private L2 and publishes its
bytes to the shared memory path. Both must acknowledge before the CU
receives the store reply. Each vector L1 can have up to 80 shared writes
awaiting acknowledgement. A shared reply frees a slot even if the private
update is pending. A dirty line can still publish twice unless the
interface can [identify the copy](#published-store-writebacks). See the
[streaming calibration](mi300x-streaming-calibration.md) for measurements
and remaining limitations.

Stores from different lanes that race on the same byte have no guaranteed winner.
Indexed BUFFER dword loads use the descriptor's address swizzle and record bounds.
Out-of-range active lanes write zero at TD's normal writeback rate, with no
memory traffic. BUFFER loads use VMCNT; FLAT/GLOBAL also use LGKMCNT.
On the TA/TD path, the CU marks non-temporal (NT) vector loads and stores
in the batch. The ROB and AT retain the hint through translation. The physical
vector L1 consumes it. Temporal loads hit or allocate on a miss and coalesce
outstanding fills. Stores do not allocate on a miss: a temporal store updates
a resident copy and a non-temporal store evicts it. Both take the same store
path. The CU labels the original line members of one store by
their aligned 64-byte sectors. Its batches, tag arbitration, and translation
lookups use the original addresses. At L1 directory issue each member
contributes only its dirty bytes to the store buffer, which holds 256 members.
After the instruction has arrived, the buffer charges a beat for each
member with bytes in a sector and one closing beat per sector. Two adjacent,
complete 64-byte sectors of the same instruction can leave together as an
aligned full-line overwrite. This avoids fetching the old L2 line. Partial
writes retain their masks. Instructions stream independently. Each L1 and
the shared shader-array link to L2 transfer one sector per cycle, so a
packed line occupies two beats on both ports. A member leaves the buffer
when its last sector has been sent. It then waits for all its sector ACKs,
for the port of its set (see
[The port of an L1 set](#the-port-of-an-l1-set)) and for its own local bank
work. A sector that follows another store's write of the same bytes, one L2
has not acknowledged yet, is acknowledged at two per cycle, the oldest first
of the members that have finished waiting: once for each member that writes
the sector and once more for each further lane, up to four lanes (see
[Wide accesses](#wide-accesses)). Other members are acknowledged as soon as
they have finished waiting.

An actual credit stall at the CU or ROB, a page hold or drain, or a conflicting
access can require some members to complete before the rest can arrive.
In these cases L1 can send the bytes that have arrived in a partial packet.
Subsequent packets carry only their own bytes. A full store buffer waits while
an older instruction is draining and releases partial packets only when
nothing is. The CU asks for a release only for the oldest outstanding store.
There is no time-based gathering window.

An NT access evicts any resident copy and leaves the line unallocated. An NT
read is forwarded to L2; an NT store takes the store path above.
A temporal store to a line being filled waits for the bank to install it.
A temporal read waits for older stores on its line to receive their lower
acknowledgements. A write completes after the lower acknowledgement and any
local bank update.
A change of policy on a busy line waits for the older operation. Independent
NT reads can overlap. Both policies use the ordinary grouped path back through
the AT and TD, including read-return bank arbitration and VGPR writeback.
This policy models the wave-scope T/NT comparison. The SC1 path above
adds device-scope traffic. Cross-XCD coherence within a kernel and L2
replacement hints remain unvalidated.

Cache swizzle is address-neutral and uses the configured L1 tag-bank mapping.
The scalar and instruction paths use their existing memory protocol. A
conventional CU binds and uses `VectorMem`. A grouped CU uses `VectorBatch[0]`
for reads and writes and leaves the legacy `VectorMem` slot disconnected. With `L1ReadBanks` set to zero, the same port
sends ordinary batched reads and the return path skips bank arbitration.

For stores, TA sends ordered address batches through the ROB and
sends their bytes and dirty-byte masks on a separate link to the same vector
AT. Both paths start at TA admission. The payload leaves TA eight cycles after
its address stage. The address undergoes tag arbitration and translation while
its payload is in transit. The data input is a six-entry queue; entering it
acknowledges the payload to TA, and a full queue holds TA's data exit. The
address exit does not wait for the data exit: 16 payloads can wait behind a
held data exit before TA stops admitting store batches, and their addresses
go on to the AT. The first payload of a stream waits about nine cycles for
its address to reach the data banks; the payloads behind it then leave one
per cycle. The
queue serves one payload at a time, in order, when its address reaches the L1
data banks: after translation, the link, the directory and the 13-cycle bank.
A payload takes one cycle per line at its busiest dword position and at least
one cycle per four lanes, so a wave's 64 lanes take at least 16 cycles however
they coalesce. Stores touching the same dword position in several lines apply
more pressure than stores touching distinct positions. The next payload starts
once L1 has taken the members of the previous one.

The default allows 16 address batches to wait for their data per CU, and
MI300X 32. A physical write requires a matching pair. The wave waits for its memory write
acknowledgment from the cache path. A migration Hold preserves the
pending data and translates the address again after Release. During a drain,
the address translator finishes admitted address batches and leaves unmatched
input available for the next Enable.

The store timing follows MI300X `strided_store` with the shared wave
layout, strides of 0 to 256 B and 1 to 16 waves. TA busy and the TA data stall
give the eight payload stages, the six-entry queue and its service; TD busy,
the TD cache stall and the round time give the single reply, the start of the
TD wait and the 24-cycle notice; the 16-wave throughput gives one sector per
cycle on the write port, two acknowledgements per cycle for the sectors that
follow another wave's write and 16 payload cycles per wave. The per-member stream beat, the whole-instruction
release and the buffer size are the structures that best reproduce the round
time. Hardware has not confirmed these structures directly. These
measurements originally used a 100-cycle L2 bank at the core clock.

Those counters were collected for temporal stores. Non-temporal stores take
the same path because their round times are the same: over the byte strides
of 8 B and more and the line strides below, the two policies differ by 2 % on
average and their medians by less than 1 %. At 0 and 4 B a non-temporal store
takes up to 50 cycles longer (305 against 265 for one wave), which the model
does not reproduce.

### Vector TLB misses

MI300X selects `amd/timing/vectortlb` with `WithVectorTLB` for both vector
address paths. Other GPUs, scalar and instruction L1 TLBs, and the shared
L2 TLB keep Akita's standard component. The ordered vector TLB uses the
published Akita translation and memory-control protocols. Its control port
participates in the command processor's migration and invalidation sequences.
A checkpoint preserves the outstanding translations, pipeline lanes,
reservations and replay deadlines.

Each MI300X vector L1 TLB holds 32 translations in one set. It buffers
requests from the vector address translator and looks up one translation per
CU cycle. Consecutive requests admitted together for the same process and
system page can share a resident hit. Each still gets a separate response.
This allows a batch crossing a 4 KiB region boundary inside a larger page to
use one lookup. A miss cannot supply that result. Independent misses can overlap, with up to 24 in flight and five
cycles between new downstream requests. The resident L2 translation path
continues to take about 99 CU cycles.

A new miss immediately replaces the least recently used translation with
an invalid tag. When the page returns it fills the reservation without a
second update to the replacement order. A younger miss can displace that tag.
The original request still gets the translation in this case.

A lookup for an outstanding page of the same process holds the head of
the queue until the translation returns. The model allows eight cycles to
retry this lookup. The input pipeline preserves request order under
backpressure while other fills can complete. The MI300X scalar, instruction
and L2 TLBs continue to merge lookups for pending pages.

For a 2 MiB-aligned wave with 264 KiB between lanes, the first TA group
(lanes 3, 7, 11 and 15) touches pages 0, 0, 1 and 1. A miss for page 0
holds the second request before page 1 can issue. With 528 KiB between
lanes, the same group visits pages 0, 1, 2 and 3. All four misses can issue
before the first replay. At 2048 KiB, nearly every request in the wave
visits a distinct page.

The command processor keeps driver-copy dispatches separate from application
launches. The MI300X setting `FlushTLBsAfterCopy` uses the existing TLB
pause, invalidate and enable sequence when an application kernel follows
a driver copy kernel. This models a cold translation working set after
staging transfers. Application launches that follow other application launches
preserve translations in ordinary runs. The profiler-pass option retains its
own invalidation policy.

#### Calibration and limits

Each row below uses temporal reads, one work-group and private wave
addresses. Cycles per round come from the difference between the 512- and
64-round dispatch medians at a 1680 MHz clock limit, divided by 448.
The previous timing model blocked lookups on a pending page, issued groups
in ascending order and chose the victim at fill time. The final two columns
give misses per round from separate MI300X
`TCP_UTCL1_TRANSLATION_MISS_sum` runs and from the simulated vector TLB.

| Waves | Lane stride | 2 MiB regions | MI300X cycles | Previous cycles | Model cycles | MI300X misses | Model misses |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 4 | 256 KiB | 32 | 258 | 256 | 256 | 0.0 | 0.0 |
| 4 | 264 KiB | 33 | 3522 | 3167 | 3573 | 30.7 | 33.0 |
| 2 | 512 KiB | 32 | 201 | 212 | 212 | 0.0 | 0.0 |
| 2 | 528 KiB | 33 | 995 | 1379 | 973 | 25.0 | 25.0 |
| 2 | 544 KiB | 34 | 1040 | 1564 | 1051 | 33.0 | 33.0 |
| 2 | 2048 KiB | 127 | 639 | 600 | 635 | 127.0 | 127.0 |
| 4 | 1024 KiB | 127 | 2857 | 3332 | 3131 | 127.0 | 127.0 |
| 8 | 512 KiB | 127 | 3959 | 5515 | 4074 | 129.3 | 127.0 |
| 16 | 256 KiB | 127 | 13414 | 12600 | 14240 | 127.0 | 132.0 |
| 4 | 512 KiB | 64 | 2145 | 2709 | 2043 | 64.0 | 64.0 |
| 4 | 512.125 KiB | 64 | 1730 | 2709 | 2043 | 64.0 | 64.0 |

With two waves over 33 regions, the previous model produced 13.9 misses
per round. Giving priority to the highest group while still choosing the
victim on fill produced about eight. Reserving the victim at issue raised
that count to 25, matching both the read and write counters. In separate
measurements with two waves over 34 through 38 regions, the counter
reported approximately 33, 35, 36, 37 and 38 misses per round. The model
reproduces that sequence.

The counter observations constrain issue and replacement order. They do
not uniquely identify a circuit, queue depth, replay delay or physical page
size. In particular, the model predicts 33 misses per round over 33 regions
with four waves, against about 30.7 for reads and 29.9 for writes.
At 512 KiB and 512 KiB plus 128 bytes, the model produces the same miss
count and time. The hardware counts also agree, but the hardware times
differ. The copy-to-application boundary is a cold-start hypothesis based on
the short dispatch durations. Profiler runs can themselves change translation
state, so these counters cannot show whether a normal dispatch flushes
every TLB.

### Dword read runs

Within an interleaved slice, the TA can collect a row of adjacent dwords
even when the next row starts in a different line. Each collected line
uses one CU and ROB member and reaches the address translator once.
The translator still arbitrates the remaining lines by bank and combines
translations by region. The return path still serves every requested
word, and TD writes every destination. Fragmented values crossing a line
keep both requests and their partial-value assembly.

This model is motivated by the 8-by-8 work-group cross section of 3DConv.
For a 64-cubed input, the MI300X counter `TCP_TOTAL_CACHE_ACCESSES`
reports 399,776 accesses, including writes. The simulator previously
issued 1,351,104 reads and 120,032 writes. Collecting runs reduces reads
to 369,024 and leaves the write count unchanged. A read counted here
includes a resident hit, an allocating miss or a merge with an outstanding
miss. Neither the counter nor a distinct-line count establishes where
hardware combines the requests. The 3DConv measurements did not include
vector L1 TLB counters.

Temporal global Strided Read checks the boundary of the rule. A four-byte
stride already takes the contiguous path. At other constant strides two
lanes in one line have different values of `lineOffset - 4 * lane`.
The new rule therefore preserves the interleaved groups. These controls
also expose remaining timing errors. With four waves and a 128-byte
stride, TA busy time is 64.0 cycles per wave per round on both MI300X
and the model. The address stall portion is 34.8 cycles on MI300X and
48.0 in the model. These slopes subtract the one-round count from the
512-round count and divide by 511 and the wave count.

### GLOBAL scalar address reuse

On MI300X, `HoldGlobalBase` models a GLOBAL load or store using its scalar
address pair until its last batch enters TA. For example, a packed wave of
`global_store_dwordx4` using `s[20:21]` supplies 16 groups. A following
`s_add_u32 s20, s20, 0x400` in the same wave can issue on the turn when
the last group enters TA or on a later eligible turn. Backpressure can
delay that last group. A smaller active mask can shorten the interval.
The functional addresses are still computed together before the first
group enters TA.

This restriction covers scalar ALU destinations overlapping either
register. Other waves, unrelated registers, VGPR-only addresses and
operations on the separate ordered service keep their previous timing.
MI355X leaves this rule disabled. See the
[address reuse measurements](mi300x-streaming-calibration.md#global-scalar-address-reuse)
for the timing hypothesis and controls.

### Wide accesses

`global_load_dwordx2` to `dwordx4` and the matching stores move two to four
dwords per lane. MI300X does not coalesce them by slice. Its counters report
no coalescable wavefront for them (`TD_COALESCABLE_WAVEFRONT`), a packed wave
of loads keeps TA busy for 41 cycles where a contiguous dword wave takes 29,
and it makes 16 cache accesses (`TCP_TOTAL_CACHE_ACCESSES`) where the dword
wave makes four. A wave makes 16 accesses with the four lanes `4i` to `4i+3`
in one line, 32 with two of them per line and 64 with a line per lane. The
model issues those four lanes together, a quad, at every stride (`WideQuads`):
16 batches and at least 16 cycles of the texture path per wave, 64 B per cycle
for dwordx4. In the original calibration, simulated L1 accesses, L2 sector
writes and TA busy cycles matched the counters at 8, 16, 32, 64 and 128 B
(TA busy within four cycles). With full-line packing, count 64-byte sectors
before packing. A single L2 transaction can now carry two sectors.

**Loads.** The lines of a quad return through one port: one quad at a time,
in the order their data arrive, with one cycle for each of its lines that
needs the same 8-byte position of the 128-byte line. Lanes at different
positions and lanes of one line return together. The quad does not use the
dword banks or the replay of one-dword loads; tag arbitration at the AT is
unchanged. Sixteen waves therefore take 16 cycles per wave while the four
lanes share a line or fall at four positions (strides up to 32 B, 96 B and
160 B, and 136 B for dwordx2), 32 with two lanes per position (64 B, 192 B),
64 with a line per lane at the same position (128 B, 256 B) and 48 for
dwordx2 at 132 B, where three lanes touch bytes 8 to 15. MI300X measures
16.0, 32.0, 64.0 and 48.0. Positions of four bytes would give 32 at 132 B.

**Stores.** A quad takes the payload path of any batch: one beat per line at
its busiest dword position. A stream of packed dwordx4 stores keeps one batch
per cycle after the first wait of its payloads (16 cycles per wave, measured
16.0 to 16.6 for 1 to 16 waves that store to their own bytes).

A store whose sectors another store has just written is slower. Sixteen
waves that store to the same bytes complete two lanes per cycle, counting at
most four lanes of a 64-byte sector: 32 cycles per wave for dword to dwordx4
at 16 to 28 B, packed dwordx4 included, and 24 for the twelve sectors of a
wave at 12 B. From 32 B the cycle per sector of the write port is the longer
time. Waves that store the same pattern to their own bytes take that cycle
per sector or their unloaded round time: 22.5, 24.6 and 28.0 cycles per wave
for dword at 20, 24 and 28 B, and 22.8 for packed dwordx4. The model applies
the acknowledgement rate of two per cycle only to a sector that follows
another store's write of the same bytes, one that L2 has not acknowledged
yet. Such a sector counts once for each line member that writes it and once
more for each further lane, up to four lanes. A store that follows nothing
is acknowledged as soon as its other waits end.

The quad, its accesses and the contrast between shared and own bytes are
measured. The return port, its 8-byte positions and the follow rule are the
simplest structures that reproduce the round times of the stride sweep of
December 8 (dwordx2 to dwordx4, 8 to 1024 B, mostly 16 waves) and the
`wide_memory` and `sustained_memory` release curves; hardware has not
confirmed them directly. For the follow rule the counters show only where
the time goes: TD waits for the cache (`TD_TC_STALL`), with no tag-conflict
stall and no additional L2 write.

Not modeled:

- One to eight waves of wide stores, packed or at 32 B, take 272 to 312
  cycles a round where MI300X measures 283 to 386 (packed dwordx4: 280
  against 344 for one wave). The measured single-wave rounds differ by up to
  16 % between December 6 and 8 (dwordx2 at 32 B: 360 and 300 cycles).
- A lane whose bytes cross a line adds a member to its quad. A quad of more
  than four lines is split, which costs a cycle that the hardware does not
  spend: with 16 waves dwordx4 at 136 B takes 36 cycles per wave against
  32.0 and dwordx2 at 132 B 50 against 48.0, and several dwordx4 strides
  between 140 and 252 B are 14 to 19 % slow.
- Two dwordx4 loads per round take 144 cycles for one or two waves against
  166 and 159.
- Sixteen waves of stores at 128 B take 64 cycles per wave against 68 to 78,
  and at 256 B 128 against 145 to 148.
- A contiguous stream of one-dword accesses without waits runs at 4.0 cycles
  per wave for loads and 4.4 for stores on MI300X; the model needs 8 and 16.
- Streams of stores that wait after every instruction reach 46 B per cycle
  with 16 waves on MI300X and 62 in the model.

### The port of an L1 set

Each CU's vector L1 admits 352 read members and has 256 separate fill
MSHRs. The physical 128-byte line number modulo four selects an L1 set.
Each set has a port that grants turns in directory issue order.

- A store takes one four-cycle turn per line of the instruction. Members
  and sectors of the same line share that turn, even when a partial store
  has been acknowledged under pressure.
- A temporal read hit takes no turn. An allocating miss takes one
  two-cycle turn. Readers merged into its pending fill share the same
  deadline. An early response must still wait for that turn.
- A wave-scope non-temporal read takes a two-cycle turn while the lower
  request proceeds. Once both allow a response, the data traverses the
  13-cycle bank pipeline with its usual handoff. This bypass does not
  allocate a vector L1 way. When the data arrives early, the trace records
  the remaining set-port wait as `.set_port` before bank work begins.
  Device-scope SC1 reads keep their separate full-line path.

Private L2 uses [paired 128-byte lines and XOR folding](mi300x-l2-folding.md).
The two halves of each aligned 256-byte pair share a slice. The vector L1
still uses modulo indexing.

### Historical set-port measurements

The following measurements and simulated comparisons describe the earlier
128-member read window, direct bypass response, and modulo L2 routing.
That model charged no set turn for a temporal fill. The simulation values
in this section predate the current defaults.

The original calibration used `strided_store` and `strided_access` with
lane strides of 1 to 256 lines (128 B to 32 KiB), 1 to 16 waves, the shared
wave layout and both cache policies. All waves use the same lines.
An odd stride spreads the 64 lines of a wave evenly over the four sets,
a stride of 2 mod 4 lines over two, and a multiple of four puts them all
in one. The table gives median measured cycles per round at 1680 MHz for
sixteen waves. Parentheses show results from the earlier model.

| | odd | 2 mod 4 | 0 mod 4 |
|---|---:|---:|---:|
| temporal store | 1060 (1024) | 2131 (2047) | 4184 (4094) |
| non-temporal store | 1059 (1024) | 2098 (2047) | 4122 (4094) |
| non-temporal read | 1024 (1024) | 1045 (1024) | 2036 (2047) |
| temporal read | 1023 (1024) | 1023 (1024) | 1023 (1024) |

- *Stores.* A round takes four cycles for each line of the fullest set: 16,
  32 and 64 lines per wave. The same holds with fewer waves once that time
  exceeds the 423 cycles of an unloaded store: two waves take 524 cycles with a
  multiple of four lines, and four waves take 533 and 1044 cycles with 2 mod 4
  and 0 mod 4.
- *Non-temporal reads.* A set takes a line every two cycles. With an odd
  stride the read return path, at one line per cycle, is the limit; with two
  sets the two limits coincide.
- *One wave* takes the same time in all three classes (423 cycles for a store,
  313 for a non-temporal read), although its 64 lines keep one set busy for
  256 or 128 cycles. The port therefore works beside the L2 access and not
  before it: a port in front of the L2 write would add its 256 cycles to a
  single wave.
- *The L2 channels are not this resource.* `TCC_WRITE` and `TCC_READ` per
  channel, collected with the same sweep, show eight of the sixteen channels
  in use at strides of 4, 8, 16 and 32 lines and all sixteen, evenly, at 64,
  128 and 256 lines. All of these strides take the time of one set.
- *Byte strides.* The port was fitted to the line strides. With a lane stride
  of 132 to 252 B each lane also has its own line, and the strides that load
  the sets unevenly are the slow ones: at 172 B one set holds 22 of the 64
  lines and sixteen waves take 1390 cycles (model 1407), at 140 B 18 lines and
  1219 cycles (1152). Below 128 B several lanes share a line. There the one
  sector per cycle of the write port is the limit (576 cycles at 36 B, 1024
  from 64 to 116 B), although the sectors spread unevenly over the sets as
  well. This is why the port takes a line once and not each of its sectors.

The original sweep left several questions open.

- The time is 2 to 4 % above four cycles per line (66, 133 and 262 cycles per
  wave for 16, 32 and 64 lines of one set). The model uses four.
- Whether a temporal read miss uses the port. Only the first round of these
  kernels fills the L1, and its time varies by 250 cycles between strides of
  one class, more than the classes differ. The earlier model left fills off
  the port.
- Whether the stores and the bypass reads of one set share the port. The
  model queues both on it; no kernel here mixes them.
- Whether the port belongs to the L1 of a CU or to something the CUs of an XCD
  share. All these kernels run one work-group on one CU.

With the private wave layout, where each wave has its own lines, sixteen waves
of stores take 1072, 1173 and 1175 cycles for the three classes. The model
gives 1024, 1024 and 1194: it is 12 % fast when every wave uses two sets.

Non-temporal reads with byte strides below 128 B are not improved by the port.
MI300X takes one cycle for each distinct line of a wave there (sixteen waves
at 68 B read 34 lines each and take 543 cycles), unless the read return path
is slower. The earlier model sent one L2 read per member of the instruction.
Its 128-member window limited sixteen waves to 864 cycles from 36 to 116 B.

The earlier model also missed an effect at strides of 127, 129 and 254 lines.
The per-channel TCC counters showed every line of the wave in one L2 channel.
These strides cancel contributions to the XOR of address bits 8 to 11 with
higher bits. A round took 2.5 to 3.1 cycles per line for stores and
non-temporal reads alike, 2590 to 3220 cycles for sixteen waves against
1024 to 2047 in the earlier model. It routed lines by the line number modulo
sixteen and omitted this service limit. Strides of 63, 65, 97, 190, 194,
222 and 226 lines were 8 to 12 % slower than the earlier model for the same
kernels, against 2 % for a typical stride. That comparison did not identify
the cause.

### Reported metrics

With `-report-all`, the SQLite table `mgpusim_metrics` records these totals
over the run. Each row names its CU, vector AT or vector L1 TLB in `Location`.

| Metric | Unit | Measurement |
| --- | --- | --- |
| `ta_busy_cycles` | CU cycles | Union of batch intervals from TA admission to address handoff and, for a split store, local payload acknowledgment. |
| `ta_address_stall_cycles` | CU cycles | Time spent presenting a ready address batch while the ROB link cannot accept it. |
| `ta_write_data_stall_cycles` | vector AT cycles | Time a write payload is valid at the data input and cannot enter the payload queue. It can coincide with an address stall. |
| `ta_data_exit_stall_cycles` | CU cycles | Time a ready write payload is held at TA's data exit because the link still holds the previous one. |
| `td_busy_cycles` | CU cycles | From the batch leaving TA through its final register write. Includes the wait for the ROB and memory, the TD pipeline, and writeback. For a store: from the handoff of its last address batch until its reply leaves TD. |
| `td_tc_stall_cycles` | CU cycles | Cycles in which TD can take the oldest memory response and none enters it. A store counts from the handoff of its last address batch until its single reply enters TD. |
| `l1v_tlb_transactions` | requests | Lookups processed by the vector L1 TLB, summed from hits, misses, and MSHR hits. Multiple requests can translate the same page. |

For each CU and unit, overlapping batch intervals count once. TA and TD can
be busy in the same cycle on different batches. The TD task marks reception
of the memory reply with a data milestone. Individual and envelope `req_out`
tasks cover the path through the ROB, address translator, and memory hierarchy.

See [the measured counters and model design](https://github.com/sarchlab/mgpusim/issues/398).

## Package routing and kernel visibility

The timing platform exposes one SPX GPU and one command processor to Driver.
The CP assigns successive work-groups to eight XCDs round-robin, preserving
the original three-dimensional work-group IDs. Each XCD reserves its own
CUs, issues at the configured per-die rate, and returns completions on its
own link. Concurrent dispatches share each physical issue slot.

Each XCD's 38 CUs share 4 MiB of private L2, organized as sixteen 256 KiB
slices. Instruction, scalar and vector caches select a slice in their own
XCD using the same physical-address XOR masks as line invalidations.
The device-wide GMMU uses a stable physical-address home for each PTE.
Outside the XCDs, all eight share 256 MiB of MALL. Each of four I/O dies
serves two HBM stacks, with sixteen 2 MiB MALL channels per stack. Each
channel has its own memory-controller path. The XCD and I/O die capacities
and channel counts follow the [AMD CDNA 3 white paper, pp. 10–11](https://www.amd.com/content/dam/amd/en/documents/instinct-tech-docs/white-papers/amd-cdna-3-white-paper.pdf#page=10).

The default MI300X model selects a channel by XORing successive seven-bit
groups of the physical 128-byte stripe number. The model extends the
private L2 slice hash to seven bits. Channel bits 1 through 4 match the
slice, so each slice can reach eight channels. Each aligned 16 KiB window
still covers all 128 channels once. For the same column in consecutive
4 KiB rows, modulo interleaving selects just four channels. The fold lets
128 such rows starting at address zero reach all 128 channels.

The physical channel function remains unverified. This timing hypothesis
applies consistently to L2 misses, direct MALL traffic and host HBM
transfers. It can affect well-distributed workloads too. Use
`mi300x.MakeBuilder().WithChannelHash(false)` to reproduce modulo
interleaving. Custom channel counts and custom stripe sizes keep modulo
interleaving.

Each MI300X MALL channel allows 44 outstanding fills from HBM. A miss
holds one entry until the response arrives, and requests that merge into
the miss share its entry. Hits and full-line writes need no new fill.
Partial writes that fetch missing data can consume entries. The directory
can issue independent lines past a busy line in its 64-entry output queue,
preserving the order of requests to that line in the queue. A miss waiting
for a free fill entry still stalls issue. The controller still has one
64-byte lane at 580 MHz. MI355X retains 512 fill entries and FIFO issue.

The [MI300X cold-read study](https://github.com/sarchlab/mgpusim/pull/436)
used `global_memory_concurrency` with the `cfd5` grid. After a 768 MiB
vector-add warmup at a 1680 MHz clock limit, reads took an additional
0.37–0.38 µs per MiB from 8 to 128 MiB. Without the warmup and clock
limit the 128 MiB read took 36.7 µs, about 3.66 TB/s. Using this higher
rate and the modeled 56-cycle HBM latency gives an effective capacity of
`ceil(3.66e12 × 56 / 580e6 / 128 / 64) = 44` lines per channel. This
estimate favors the faster streams. In an 8 MiB check, simulated read
time rose from 3.90 to 4.40 µs against 5.53 µs measured. The 8 and
32 MiB write times were unchanged. Mixed traffic can affect both reads
and writes. The physical queue sizes, arbitration and cause of the
warmup dependence remain unknown.

At a simulated kernel's completion, the CP drains admissions to all private
L2s and orders dirty data written through the MALL. It waits for memory-side
acknowledgements before invalidating every private copy of the modified
physical lines, including the copy of the XCD that wrote the line: the next
kernel reads a written line from the MALL on every XCD. If different XCDs
wrote different bytes of a line, each of them writes the line back with its
own dirty-byte mask. Unmodified lines remain warm. Dirty replacements during
the kernel participate in the same procedure. Completion is reported to
Driver after the L2s are enabled again. A kernel's recorded duration includes
this release. The CP issues a given control phase to all private L2 slices
and collects ready acknowledgements in parallel. The last slice to
acknowledge determines when it can proceed.

Each MALL channel has an interface between the private L2s and the MALL.
It splits a 128-byte L2 line into two 64-byte MALL lines. The channel
uses a local set index for each pair of sectors. Its interface serves
one sector per 700 MHz beat. The HBM model uses one pipelined lane per
channel at 580 MHz with 56 stages. These rates represent bandwidth
limits. The single lane cannot reproduce independent bank conflicts.

The interface has one write in flight to a MALL line at a time. A write that
arrives while an earlier write to its MALL line is unanswered waits at the
interface, and the writes that wait for one line leave as a single write when
that answer arrives: later bytes replace earlier ones and the dirty-byte
masks are joined, so no byte is written that no XCD wrote. The interface
acknowledges a writeback to its L2 only after the MALL has acknowledged every
write that carries the bytes of that writeback. The release therefore still
waits for all dirty data, and the record of the XCDs that wrote and hold a
line is the same as without combining. A fill waits behind a write to its
MALL line that has not left the interface.

### Published store writebacks

On the standard MI300X preset, a full, aligned 128 B device-scope
store can leave two copies of the same update. The vector L1 sends one
to the private L2 and one through the shared interface. After both
acknowledgements, the shared interface can retire a matching private
writeback without sending either 64 B sector again. The private L2
still allocates, updates and evicts its copy. The L2 receives its
usual reply and the release directory records both sectors. Each
interface can retire one such writeback per tick alongside a lower
transfer. The writeback can be at the FIFO head at the start of issue
or become the head when the preceding request sends its last fragment.
In either position it needs reply credit and must pass the same ordering
and ownership checks. If the reply port is full, regular forwarding
buffers the request when a lower slot is available and waits for reply
credit at completion.

For this to be safe, every vector L1 reports both gathered and direct
writes to the directory before sending them. A packed full overwrite
can start a publication on an untouched physical line or replace a
confirmed publication from the same vector L1 Through port. This
immediately removes the previous version's eligibility. The directory
records the private and shared request IDs. Each 64 B sector must
acknowledge the same shared parent exactly once, including in combined
transfers. The L1 matches both replies and confirms the private request
ID in the same fence epoch. Both sectors must still identify the same
Through port on the sole writing XCD.

Any overlapping store, partial update, ordinary store, change of source,
external write or range invalidation disqualifies the line until a full
fence. A real private writeback blocks it as soon as the first fragment
enters regular forwarding. Akita v5.7.3's private L2 holds an evicted
physical line in `EvictingList` until the writeback reply. Its directory
checks this before allowing requests to bypass, so a later local store
cannot complete ahead of an older queued eviction of the same line.
Maintenance drains separately. A local reply consumes the publication
only at the correct private slice, with neither sector waiting nor in
flight at the interface. It preserves the readers of each sector for
release. A full fence or cache clear resets the history and advances
the epoch, so a late reply cannot confirm a new store.

The history uses two bits per 128 B line in sparse 4 KiB regions.
Request IDs and the sector mask are kept only while waiting for replies.
Confirmed sectors use the existing publication entry to identify the
Through port and its XCD. The count of regions and the count of pending
lines are each bounded by the total number of private L2 lines. Overflow
uses regular forwarding until the next fence. These are simulator storage
limits. Checkpoints include the history, epochs and pending IDs and verify
the mapping of port numbers to publishers. Custom devices default to
regular forwarding. The preset relies on page tables occupying reserved
physical frames, scalar and atomic writes and incoming RDMA using the
shared path, and host transfers using the existing range maintenance.
See the [isolated traffic comparison](mi300x-streaming-calibration.md#repeated-publication-of-scoped-stores).

### Private copy eviction costs

Evicting the copies takes time. From the start of the release, each XCD
writes back and evicts its copies one 64-byte sector after another. A written
sector takes

| the XCD's copy of the line | time | measured on |
|---|---|---|
| held before another XCD published the sector, and only other XCDs wrote the line | 0.665 ns | Altis CFD update kernel |
| first filled after another XCD published the sector through SC1 | 0 ns | same-dispatch producer and consumer |
| written by this XCD, which already held the line when the kernel started | 0.43 ns | Altis CFD copy and update kernels |
| written by this XCD, which first held the line in this kernel | 0.105 ns | `global_memory_concurrency` write kernel |

The XCDs work in parallel, next to the writeback, and the L2s are enabled
on the CP's first clock edge after the slowest XCD is done. The times are
fixed and do not follow the core clock; only the peer time was measured at a
second clock limit. A kernel that rewrites data that several XCDs have read
therefore ends later than one that writes the same bytes into lines that no
XCD held.

An SC1 store publishes its bytes to the shared path before a consumer
can read them from there. The directory records which sectors had already
been published when each XCD first filled the line. A reader then pays
only for sectors it could hold from before publication. The model treats
the first subsequent L2 writeback of a sector from its publishing XCD as
the duplicate of the SC1 write. An intervening ordinary write on that XCD
is indistinguishable at this interface. If the L2 acknowledgment arrives
first, the later SC1 acknowledgment starts a new publication. A reader
between the acknowledgments is then charged for its copy. The directory
uses the order in which the memory-side adapter processes responses.
A delayed fill carrying older bytes can therefore count as a new copy
if the adapter processes the SC1 acknowledgment first. These
approximations affect eviction time only. The CP still invalidates
every copy of every written line and waits for every writeback acknowledgment.

On a 1680 MHz MI300X, 128 single-wave producers on four XCDs wrote
512 KiB, 1 MiB or 2 MiB in equal tiles with SC1 dwordx4 stores. Readers
on one, two or four other XCDs loaded the same tiles or a disjoint copy
with ordinary or SC1 dwordx4 loads. Each tile used a release flag with
bounded acquire polling. All values and XCC IDs were checked. Subtract
the span of the wave timestamps (`s_memrealtime`) from the rocprofv3
dispatch duration to estimate startup and release together. The largest
absolute difference between the seven-run median residuals was 192 ns
for ordinary loads and 144 ns for SC1 loads. Zero additional release
cost for these readers is a model approximation.

A control primed the readers before a synchronization and the writer
dispatch. At 1 MiB the median writer duration rose by 2767, 1283 and
401 ns for ordinary readers on one, two and four XCDs respectively.
With SC1 readers the increases were 3088, 1523 and 721 ns. Both controls
support retaining a release cost for pre-existing copies. The model keeps
the 0.665 ns per sector fitted to Altis CFD. These controls establish
the timing difference without independently validating that rate.
MI355X uses the same CDNA path, with the peer timing extrapolated
from MI300X.

The model charges an XCD for at most 2 MiB of written sectors of its own
lines. The measurement behind the limit is that the cost of the write-only
kernel below stops growing at that size, and it covers only lines the writer
did not hold before. Why the cost stops growing was not measured; an L2 that
writes older lines back while the kernel runs would explain it. That lines
the writer held share the same 2 MiB, and that they count before the others,
are assumptions.

The memory side decides which XCDs hold a line, from the fills and writebacks
that pass it. An XCD holds a line from the time it fills or writes it back
until a release evicts it, or until a page migration has dropped the frame of
the line from every L2 slice. The migration leaves the writes to the frame
recorded, so the next release still invalidates those lines. The record of an
XCD keeps at most 32,768 lines (4 MiB, the size of its L2): a line that takes
it beyond that drops the line that was recorded longest ago.

The record is an estimate of what the L2s hold, and it errs in both
directions. The simulated eviction counts and times are not a bound on either
side.

It can keep a line that the L2 has replaced. This begins when one L2 set
overflows, which takes seventeen lines of one set of one slice, however
little data the XCD holds:

- An L2 replaces a clean line without a message. The record keeps the line
  until that XCD has recorded 32,768 newer lines. A peer's write to the line
  still costs that XCD 0.665 ns per written sector.
- An L2 that replaces a dirty line writes it back with the same request as
  at a release. The record keeps the writer as a holder, and the line still
  costs its writer 0.105 ns or 0.43 ns per written sector.

Such a line adds at most its two sectors to the eviction of that one XCD
(1.33 ns as a peer, 0.21 ns or 0.86 ns as the writer), and the release grows
only if that XCD is the slowest.

It can also miss a line that the L2 still holds. The record drops its oldest
line whichever L2 set that line is in, while the L2 replaces lines set by
set, so the L2 may keep the dropped line. A peer's write to it then costs the
XCD nothing, although the XCD has a copy to evict. The line stays missing
when the record shrinks again: a release or a page migration removes other
lines from the record and does not bring this one back. The XCD is recorded
as a holder of the line again only when it fills the line or writes it back,
which a hit in its L2 does not do, or after the Driver's flush has emptied
the L2s and the record together.

Either error can also move a written line between the two writer times.

The two errors have separate tests. The platform test of replaced lines runs
the MI300X L2s and overflows one L2 set, far below the size of the record, so
it measures only lines that the record keeps too long. Dropping the oldest
line is tested in the directory by itself, with a record of two lines and no
L2. No test fills the record of an XCD on the platform, so the lines the
record misses are not measured against the L2s.

The invalidation does not use the record: every XCD invalidates every
written line, so the data a later kernel reads are exact.

The eviction counts follow MI300X counters. `TCC_PROBE` and
`TCC_PROBE_EVICT` were collected for five dispatches of Altis CFD (update
launches #4 and #8, flux #5, copy #9 and step factor #10) at 500, 30,000,
50,000, 75,000 and 100,000 cells. In all 25 combinations the raw value of
either counter is twice the number of pairs of a written 128-byte line and an
XCD that holds it, derived from the mesh: the update launches at 50,000 cells
count 64,150, which is 32,075 such pairs. The model counts one eviction for
each written 64-byte sector and holding XCD, two for such a pair, and its
count equals the raw counter value in all 25 combinations. The sector counts
below are in that unit. No counters were collected for larger meshes. The
`TCC_MISS` counts of the two update launches are consistent with the writer's
copy being evicted as well.

The times come from kernel-trace durations at a 1680 MHz clock limit.

- *Peers.* The update kernel rewrites lines that up to five other XCDs
  read in the flux kernel. From 30,000 to 75,000 cells it takes 6.3 to 6.5 µs
  longer while each XCD evicts 8,381 more peer sectors and 1,750 more of its
  own. The differences are the same with both clock limits at 1200 MHz. At
  100,000 cells the mesh has fewer shared lines, and the kernel is 3 µs
  faster than at 75,000; the update measurement at that size was held out
  of the fit.
- *Lines the writer held.* The copy kernel writes lines that only the
  writing XCD read before. From 50,000 to 100,000 cells it takes 0.80 to
  0.92 µs longer for 1,950 more sectors per XCD. This fit uses the copy
  measurement at 100,000 cells. The update kernel's own sectors give 0.42 to
  0.45 ns independently.
- *Lines the writer did not hold.* The write-only kernel takes 0.24 to
  4.2 µs longer than its control from 1.5 MB to 16 MiB, of which the
  simulated kernel already has a part; the rest is 0.10 to 0.14 ns per
  sector. From 16 to 32 MiB (2 to 4 MiB per XCD) that cost does not grow.
  PolyBench Jacobi2D is consistent with a difference between the two kinds
  of written lines: its first launch writes its output for the first time
  and is 2.2 µs faster at n = 1024 than its later launches, which rewrite
  lines they held. The model's difference there is 2.7 µs (0.325 ns for each
  of 8,192 sectors per XCD). Nothing else was done to attribute the Jacobi2D
  difference to the written lines.

Whether the two writer times follow the core clock was not measured. An XCD
that reads and then writes a line in one kernel is charged the lower writer
time, because no measurement covers that case.

A line is classified once for each XCD, not for each sector. On an XCD that
wrote any sector of a line, every written sector of the line counts at that
XCD's writer time, including the sectors that another XCD or a peer GPU
wrote. Two XCDs that write the two halves of one line are each charged two
writer sectors and no peer sector. This is an assumption: the CFD counters
give pairs of a line and an XCD, and no measurement has two writers of one
line.

The model is checked against the Altis CFD update kernel. From 15,000 to
100,000 cells the median of its later launches is within 7 % of the measured
median. The update measurements at 15,000, 20,000 and 100,000 cells were
held out of the fit. No measurement at 15,000 or 20,000 cells was used. At
100,000 cells the copy measurement was used for the writer time above, so
that size is not independent of the calibration; its simulated value comes
from a two-timestep run. The first launch (#4) of the update kernel is
within 12 % over that range: 12 % too slow at 20,000 cells and 7 % too fast
at 100,000.

At 500 and 5,000 cells the later launches are 27 % and 19 % too fast. A
relaunched kernel has almost no fixed time in the simulator, and a fixed
time per dispatch would explain a difference of this size. That was not
tested.

With larger meshes the later launches are too slow, by 25 % at 150,000
cells and by 64 % at 200,000 in a two-timestep run. The measured update
time is 15.2 µs and 13.4 µs at those sizes, and 15 to 21 µs up to a million
cells. The cause of the difference was not measured: the counters above
stop at 100,000 cells. That the real L2s keep fewer peer copies than the
record assumes once an XCD touches more data is an untested hypothesis.

This policy models visibility between ordered kernels. The simulator does
not snoop private L2s while work-groups execute. The order of the steps
inside the release, and that each XCD evicts its copies one after another
while the XCDs work in parallel, are modeling assumptions fitted to kernel
durations, not a measured MI300X firmware sequence. Host DMA
uses the existing Driver flush for kernel-touched allocations. Page migration
uses its per-page drain, writeback and invalidate protocol. Ordinary peer
RDMA requests use the shared MALL, and peer writes cause stale private copies
to be discarded before the next kernel dispatch on the receiving GPU.

The MI300X vector AT sends sector metadata to its dedicated L1. If the AT routes writes to multiple independent caches, it sends ordinary masked writes so each destination can complete its requests independently.

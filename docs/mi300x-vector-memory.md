# MI300X vector memory

A timing CU shares one texture address (TA) pipeline and one texture data
(TD) pipeline across its SIMD units. The MI300X builder sets both pipelines to 25 cycles, with up to four memory
requests per batch and 16 dword VGPR writes per CU per cycle.
`WithTexture` configures the grouped path.

1. The TA divides a wave into four 16-lane slices. Uniform or naturally
   contiguous addresses within a slice coalesce together. Other addresses
   coalesce within the four lane groups `i, i+4, i+8, i+12` of that slice.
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
the same resident page hit this TLB. The cache handles physical data accesses
with modulo set indexing and a 13-cycle bank latency on the TA/TD path.
The virtual tag-bank arbitration cost has already been paid at the AT.

The L2 data bank takes 100 cycles per pipeline visit. Read hits traverse
it. On a clean read miss, L2 sends the fetch directly to the lower cache;
the returning line traverses the same L2 bank pipeline before the waiting
readers receive their data. A dirty victim requires another bank visit for
eviction. The L2 calibration therefore also affects dependent reads served
by MALL or HBM.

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
Once every member of the instruction has arrived, the buffer streams its
sectors to L2 as masked writes, one sector at a time per instruction: a beat
for each member with bytes in the sector and one closing beat. Instructions
stream independently, and the L1's write port to L2 takes one sector per
cycle. A member leaves the buffer when its last sector has been sent, and
holds no entry after that. It then
waits for all its sector ACKs, for the port of its set (see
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
This policy models the wave-scope T/NT comparison; additional scope-specific
coherence and L2 replacement hints are outside this model.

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
time; hardware has not confirmed them directly. L2 keeps its 100-cycle bank.

Those counters were collected for temporal stores. Non-temporal stores take
the same path because their round times are the same: over the byte strides
of 8 B and more and the line strides below, the two policies differ by 2 % on
average and their medians by less than 1 %. At 0 and 4 B a non-temporal store
takes up to 50 cycles longer (305 against 265 for one wave), which the model
does not reproduce.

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
for dwordx4. The simulated L1 accesses, L2 sector writes and TA busy cycles
match the counters at 8, 16, 32, 64 and 128 B (TA busy within four cycles).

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

The vector L1 has four sets, selected by the 128-byte line number modulo four.
Each set has one port for the lines it does not serve from a resident copy:
the lines of a store instruction and the lines of a non-temporal read. The
port takes a stored line for four cycles and a line read around the cache for
two, in the order of their directory issue. It takes a line of a store once,
however many sectors of the line and members of the instruction carry its
bytes, and also when a release under pressure has answered one member of the
line before the next arrives. The port works while L2 does: L1 answers such
an access once L2 has answered and the port has finished the line. Temporal reads are served from
resident lines and fills and do not use the port.

The port follows `strided_store` and `strided_access` with lane strides of 1
to 256 lines (128 B to 32 KiB), 1 to 16 waves, the shared wave layout and both
cache policies. All waves use the same lines. An odd stride spreads the 64
lines of a wave evenly over the four sets, a stride of 2 mod 4 lines over two,
and a multiple of four puts them all in one. The table gives the median of
the measured cycles per round at 1680 MHz for sixteen waves, and the model in
brackets:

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

What the measurements do not show:

- The time is 2 to 4 % above four cycles per line (66, 133 and 262 cycles per
  wave for 16, 32 and 64 lines of one set). The model uses four.
- Whether a temporal read miss uses the port. Only the first round of these
  kernels fills the L1, and its time varies by 250 cycles between strides of
  one class, more than the classes differ. Fills are left off the port.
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
is slower. The model sends one L2 read for each member of the instruction,
and its 128 reads in flight limit sixteen waves to 864 cycles from 36 to
116 B.

Lane strides of 127, 129 and 254 lines are a different effect, which the model
does not have. The per-channel TCC counters show every line of the wave in
one L2 channel there: the channel number is an XOR of address bits 8 to 11
with higher bits, and these strides cancel in it. A round then takes 2.5 to
3.1 cycles per line for stores and non-temporal reads alike, 2590 to 3220
cycles for sixteen waves against 1024 to 2047 in the model. The model routes
lines to its sixteen L2 slices by the line number modulo sixteen, and a slice
has no such service limit. Strides of 63, 65, 97, 190, 194, 222 and 226 lines
are 8 to 12 % slower than the model for the same kernels, against 2 % for a
typical stride. That is not explained.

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
XCD. The device-wide GMMU uses a stable physical-address home for each PTE.
Outside the XCDs, all eight share 256 MiB of MALL. Each of four I/O dies
serves two HBM stacks, with sixteen 2 MiB MALL channels per stack. The model
stripes successive 128-byte physical regions across these channels, cycling
across I/O dies first. Each channel has its own memory-controller path. The
stripe order is a model choice. The XCD and I/O die capacities and channel
counts follow the [AMD CDNA 3 white paper, pp. 10–11](https://www.amd.com/content/dam/amd/en/documents/instinct-tech-docs/white-papers/amd-cdna-3-white-paper.pdf#page=10).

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

Each MALL channel has an interface between the private L2s and the MALL,
which splits a 128-byte L2 line into its two 64-byte MALL lines. The
interface has one write in flight to a MALL line at a time. A write that
arrives while an earlier write to its MALL line is unanswered waits at the
interface, and the writes that wait for one line leave as a single write when
that answer arrives: later bytes replace earlier ones and the dirty-byte
masks are joined, so no byte is written that no XCD wrote. The interface
acknowledges a writeback to its L2 only after the MALL has acknowledged every
write that carries the bytes of that writeback. The release therefore still
waits for all dirty data, and the record of the XCDs that wrote and hold a
line is the same as without combining. A fill waits behind a write to its
MALL line that has not left the interface. A line that a single XCD writes
back passes as before.

Evicting the copies takes time. From the start of the release, each XCD
writes back and evicts its copies one 64-byte sector after another. A written
sector takes

| the XCD's copy of the line | time | measured on |
|---|---|---|
| held, and only other XCDs wrote the line | 0.665 ns | Altis CFD update kernel |
| written by this XCD, which already held the line when the kernel started | 0.43 ns | Altis CFD copy and update kernels |
| written by this XCD, which first held the line in this kernel | 0.105 ns | `global_memory_concurrency` write kernel |

The XCDs work in parallel, next to the writeback, and the L2s are enabled
on the CP's first clock edge after the slowest XCD is done. The times are
fixed and do not follow the core clock; only the peer time was measured at a
second clock limit. A kernel that rewrites data that several XCDs have read
therefore ends later than one that writes the same bytes into lines that no
XCD held.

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

## Reads from the MALL and from HBM

A kernel reads data from the MALL while the MALL holds them, and from HBM
otherwise. The data of a host copy are in HBM. The simulated MALL used to
take every write, host copies included, and to answer every read as fast as
it was asked: the read kernel of `global_memory_concurrency` took 14.1 µs
for an 80 MiB cfd5 payload against 34.9 µs measured.

### Measurements

A process brings a payload and the MALL into one state with host copies and
the kernels of `global_memory_concurrency`, runs the control kernel and then
reads the payload with `global_memory_read`. The times are kernel-trace
medians of that read over five to seven processes, in µs, for the cfd5 grid
at a 1680 MHz clock limit. A wave reads one bundle of five loads; the
control kernel has the same loop without the loads. The last column is the
time for each further MiB from 48 to 112 MiB.

| the payload before the read | 48 MiB | 80 MiB | 112 MiB | per MiB |
|---|---|---|---|---|
| (control kernel) | 7.7 to 7.9 | 11.8 | 16.0 to 16.2 | 0.13 |
| a kernel wrote it | 12.7 to 12.8 | 19.2 to 20.0 | 25.3 to 25.7 | 0.20 |
| a kernel wrote it, the host wrote it | 16.2 | 25.4 to 26.7 | 34.1 | 0.28 |
| a kernel wrote it, the host read it | | 25.9 to 27.2 | | |
| a kernel wrote it and then 768 MiB of other data, which a host copy dropped from the MALL | 15.0 | 23.9 to 25.0 | 32.0 | 0.27 |
| the same, and a kernel read the other data again | 14.7 | 23.9 to 25.0 | 32.2 | 0.27 |
| a kernel wrote it and then 768 MiB of other data | 23.5 to 23.7 | 38.6 to 40.0 | 53.8 | 0.47 |
| the same, and the host wrote the payload | 24.0 | 39.7 | 53.5 | 0.46 |
| a kernel wrote it, the vector-add warmer ran | 19.2 | 30.0 to 33.9 | 41.1 | 0.34 |
| the host wrote it, the vector-add warmer ran | 18.8 | 31.1 to 33.7 | 41.1 | 0.35 |

The last row is the state of the reference measurements, in which the read
kernel is the first launch of its process: 20.7, 34.9 and 45.9 µs. Repeated
that way on the device of the table, the 80 MiB read took 31.9 and 36.8 µs.

- *A host copy leaves no line in the MALL.* After a host write or a host
  read of a payload that the MALL held, the kernel takes the time of a
  payload that the MALL does not hold, and it reads the values that the host
  wrote. A host write of a payload that the MALL did not hold changes
  nothing. The copies are SDMA copies: the SDMA queue of the process
  advances only during them. With `HSA_ENABLE_SDMA=0` a kernel does the copy
  and the read takes 18.8 µs at 80 MiB, the time of a payload in the MALL.
- *A read from HBM costs by the line that it replaces in the MALL.* The
  kernel takes 0.27 µs per MiB when the lines it replaces were dropped by a
  host copy or were read from HBM themselves, 0.47 µs when a kernel wrote
  them, and 0.34 to 0.35 µs after the warmer, which reads two lines for each
  line it writes. The reference measurements give 0.37 to 0.39 µs.
- *The state changes the rate more than the latency.* With 32 waves (fixed8)
  and 80 MiB, a bundle takes 291 to 294 ns longer than in the control kernel
  when the MALL holds the payload and 380 to 396 ns in every other state of
  the table.
- *The L2s keep nothing between kernels.* A second read takes 18.6 to
  19.9 µs at 80 MiB, and every read sends one request for each 128-byte
  line.
- *Stores.* The cfd5 write kernel sends 1,310,720 64-byte writes for 80 MiB
  and 263 read requests. Its control sends 168.

About 2 % of the launches take 43 to 53 µs at 80 MiB, and the time after the
warmer shifts by 4 µs between rounds of processes.

### Model

- *Host copies.* The DMA engine reads and writes the HBM channels below the
  MALL. After the accesses of a copy it sends an invalidation of the copied
  range to the MALL channels of the copied stripes and answers the copy when
  they have dropped their lines. Whether the copy of the device passes the
  MALL was not measured; the model has the state that was: no line of the
  copy in the MALL.
- *Reads from the MALL.* The interface between the L2s and a MALL channel
  gives the 64-byte reads of the channel one turn every 1.55 ns
  (`WithMALLReadPicoseconds`), 5.3 TB/s for the 128 channels, which is also
  the peak memory bandwidth that AMD states for the device. A read leaves
  for the MALL in the first cycle that is not before its turn. Writes pass
  the reads that wait.
- *Reads from HBM.* Each HBM channel has an interface below its MALL
  channel. It gives the reads of the MALL for lines that the MALL does not
  hold one turn every 2.15 ns (`WithHBMReadPicoseconds`), 3.8 TB/s. The
  round trip of the DRAM controller behind it takes 96 ns as before.
- *Lines that a kernel wrote.* The simulated MALL writes a line to HBM when
  it gets it. The interface of the HBM channel keeps a record of the lines
  that a kernel wrote and that have not left the MALL since, in the order
  in which the MALL got its lines. When the 32,768 lines of a channel are in
  use, a new line replaces the oldest. A read from HBM whose line replaces a
  line of the record has its turn 1.5 ns later (`WithMALLWriteBack`):
  2.2 TB/s for a stream of such reads. A host copy takes its lines out of
  the record.
- *The MALL of a new GPU.* The references ran the warmer before the kernel.
  A simulated GPU starts with the MALL that fits their rates: full, with
  every second line written by a kernel. The second argument of
  `WithMALLWriteBack` sets another share or an empty MALL.
- *Stores.* A store takes no turn at either interface and adds no line when
  the L2 fetches its line; the write of the line adds it. The vector L1
  reports every store it issues until the L2 has written that line back. The
  device sends no read for a store; the simulated L2 fetches a line before it
  writes part of it.

That the MALL of the device keeps a kernel's lines unwritten and writes one
to HBM when another line takes its place is an inference from the times
above. No counter was read for it.

The three rates come from the times per MiB of the table: 0.20 µs for a
payload in the MALL, 0.27 to 0.28 µs for lines that replace none of a
kernel, and 0.47 µs for lines that each replace one. For the MALL of a new
GPU, one kernel-written line in three gives 0.34 µs per MiB, the time after
the warmer in the table, and one in two gives 0.37 µs, the time of the
reference measurements. The model uses one in two.

### Simulated times

One simulated process for each size has the host write a payload and a
kernel read it as the first kernel, as in the references. A kernel then
writes a second payload, the control kernel and the read kernel run on it,
the host writes it, and the read kernel runs again. The times are in µs,
with the measured ones in parentheses.

| the payload before the read | 48 MiB | 80 MiB | 112 MiB |
|---|---|---|---|
| (control kernel) | 8.6 (7.7 to 7.9) | 13.9 (11.8) | 19.2 (16.0 to 16.2) |
| the host wrote it, new GPU | 20.5 (18.8, reference 20.7) | 33.1 (31.1 to 33.7, reference 34.9) | 45.1 (41.1, reference 45.9) |
| a kernel wrote it | 11.1 (12.7 to 12.8) | 18.3 (19.2 to 20.0) | 24.6 (25.3 to 25.7) |
| a kernel wrote it, the host wrote it | 15.1 (16.2) | 25.1 (25.4 to 26.7) | 34.0 (34.1) |

A 48 MiB payload that a kernel wrote, and that 384 MiB of kernel-written
data then replaced in the MALL, is read in 24.5 µs, against 23.5 to 23.7 µs
measured with 768 MiB, and in 11.1 µs the second time. After a host read of
a kernel-written 48 MiB payload the simulated kernel takes 15.2 µs.

With the flags for host-written lines that this model replaces, the first
read of a host-written 48 MiB payload took 20.9 µs and the read of a
kernel-written one 8.7 µs, the time of every read in v5.6.3. The flags also
read at that speed a payload that had left the MALL: with a MALL of 32 MiB,
a kernel-written payload of 6 MiB that 48 MiB of kernel-written data had
replaced was read in 2.6 µs, next to a control of 1.9 µs. This model reads
it in 4.4 µs, and in 3.4 µs after the host wrote the 48 MiB.

What the model leaves out, and what was not simulated again:

- *The control kernel and the fixed time of a kernel.* The simulated control
  kernel dispatches 1 MiB of waves every 0.165 µs against 0.13 µs measured:
  it is 10 to 19 % slower than the controls of the table and 18 to 23 %
  slower than those of the references, as before. A kernel has less fixed
  time in the simulator than on the device. With the measured rate, the
  read of a payload in the MALL is 0.7 to 1.7 µs too fast at the three
  sizes. The write kernel takes 12.1, 17.4 and 22.4 µs against 13.8, 21.0
  and 26.2 µs in the references; with the flags it took 12.6 µs at 48 MiB.
- *The fixed grids.* They stay too fast, as before. With 32 waves and
  16 MiB the control kernel takes 0.78 of the measured time, and a bundle
  adds 337 ns from HBM and 233 to 235 ns from the MALL, against 380 to
  396 ns and 252 to 294 ns measured. The turns do not change the latency of
  a read.
- *Other sizes and benchmarks.* Only the three sizes above were simulated
  with this model, not the 25 payload sizes of the four grids. In
  `xcd_line_handoff`, a consumer kernel reads 16 MiB that a producer kernel
  wrote in 40.3 µs and 16 MiB that the host initialized in 56.5 µs. The
  simulator has 34.7 and 48.6 µs: 13.8 µs more for the host-initialized
  buffer against 16.1 µs measured and 1.2 µs in v5.6.3. The measured
  host-initialized buffer takes 3.3 to 3.5 µs per MiB at every size from 16
  to 384 MiB, and the producer's buffer takes the same from 288 MiB, beyond
  the MALL; those sizes were not simulated again.
- *The order of the lines in the MALL.* The record keeps the order in which
  a channel got its lines. The simulated MALL replaces the least recently
  used line of a set of 16. The record does not know the lines that the MALL
  read and a host copy dropped: a later read from HBM replaces an older line
  where the device has a free place.
- *The MALL without the warmer.* Without the warmer, at a clock that was not
  held, the cfd5 read kernel took 36.7 µs at 128 MiB against 50.6 µs with
  it, the rate of lines that replace none of a kernel. From 24 to 56 MiB it
  was within 7 % of its time with the warmer. What the MALL held in those
  processes is not known.
- *How the channels share the rates.* The payloads spread their reads evenly
  over the channels. The model limits each channel by itself.
- *The clock.* All of this was measured at one core clock. From 4 MiB, a
  read request is outstanding for 782 to 791 cycles (`TCC_EA0_RDREQ_LEVEL`
  over `TCC_EA0_RDREQ`) with 32 waves, 877 to 1,022 with 1,024 waves, and
  2,028 to 3,346 in cfd5.

Kernel code and arguments are host-written as well, so every kernel reads
them from HBM. One pass over a kernel body in `code_fetch_latency` takes
0.96 to 1.01 of the measured time from 1,024 operations, against 0.66 to
0.69 in v5.6.3. The smallest bodies were already too slow: 1.71 µs against
1.20 µs measured for 16 operations, and 2.64 µs against 2.37 µs for 256.

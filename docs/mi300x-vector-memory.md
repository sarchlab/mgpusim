# MI300X vector memory

A timing CU shares one texture address (TA) pipeline and one texture data
(TD) pipeline across its SIMD units. The MI300X builder sets both pipelines to 25 cycles, with up to four memory
requests per batch and 16 dword VGPR writes per CU per cycle.
`WithTexture` configures the grouped path.

1. The TA divides a wave into four 16-lane slices. Uniform or naturally
   contiguous addresses within a slice coalesce together. Other addresses
   coalesce within the four lane groups `i, i+4, i+8, i+12` of that slice.
   One member covers one configured cache block. Each batch fits the ROB
   entrance width. All entries and any active fallback in the CU address mapper
   must route to the same batching ROB, which preserves issue order.
2. One batch enters TA each cycle. The next wave can start once the previous
   wave has supplied its last batch. The last TA stage presents one batch directly to
   the ROB. The batch occupies that stage until the ROB input port accepts it.
   On that edge TA releases the stage, reserves the return slots and starts TD
   accounting. Insufficient return slots also hold the batch at the TA exit.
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
   without reserving the shared bank ports for that extra time. The ROB retires completed batches in CU issue order.
4. One complete reply batch enters TD each cycle. A ready read remains at the
   exit until all its lane/register destinations have consumed writeback slots.
   Unaligned values are assembled from the returned blocks. Stores traverse TD
   and complete without consuming VGPR slots. TD retires at most one batch per
   CU cycle, including store batches. The last batch decrements the wave's
   memory counters and completes the instruction.

A load's TD writeback and its VM counter notification can occur at different
times. The load's own notification deadline is the latest of its last read
handoff plus 76 cycles, first read batch writeback plus 24 cycles, and last
read batch writeback plus `4 + floor(1.5 × (depth − 1))` cycles. Here
`depth` is the largest number of distinct dwords at one of 16 dword
positions within a SIMD16 slice. Broadcasts count once. A load can share an
earlier pending CU notification. Register writes and TD busy time end at
writeback.

For `s_waitcnt vmcnt(N)`, the scheduler counts both operations still in the
memory units and TD-retired operations whose completions are not yet visible
to this wave. For example, if one operation is still in flight at
`vmcnt(1)`, all older TD writebacks must be visible before the wave proceeds.
If all operations have returned, the youngest TD completion may remain
pending. A zero threshold requires every completion. TD completions become
visible in retirement order within a wave, so a TD store can share an older
read's deadline. An independent counter user such as a FLAT access to LDS
completes on its own path.
The completion, replay, and writeback timing are empirical fits to temporal
strided access and vector pointer chasing on MI300X.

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
Temporal and non-temporal loads share the same timing path. Cache swizzle is
address-neutral and uses the configured L1 tag-bank mapping. The scalar and
instruction paths use their existing memory protocol. A conventional CU binds
and uses `VectorMem`. A grouped CU uses `VectorBatch[0]` for reads and writes and leaves the legacy
`VectorMem` slot disconnected. With `L1ReadBanks` set to zero, the same port
sends ordinary batched reads and the return path skips bank arbitration.

With `-report-all`, the SQLite table `mgpusim_metrics` records these totals
over the run. Each row names its CU or vector L1 TLB in `Location`.

| Metric | Unit | Measurement |
| --- | --- | --- |
| `ta_busy_cycles` | CU cycles | From batch admission to TA until the batch leaves TA, including stalls at its output. |
| `td_busy_cycles` | CU cycles | From the batch leaving TA through its final register write or store completion. Includes the wait for the ROB and memory, the TD pipeline, and writeback. |
| `l1v_tlb_transactions` | requests | Lookups processed by the vector L1 TLB, summed from hits, misses, and MSHR hits. Multiple requests can translate the same page. |

For each CU and unit, overlapping batch intervals count once. TA and TD can
be busy in the same cycle on different batches. The TD task marks reception
of the memory reply with a data milestone. Individual and envelope `req_out`
tasks cover the path through the ROB, address translator, and memory hierarchy.

See [the measured counters and model design](https://github.com/sarchlab/mgpusim/issues/398).

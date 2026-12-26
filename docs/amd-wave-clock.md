# Replaying AMD wave clocks

Use `-wave-clock=run.json` with `-timing -verify` to measure an instrumented
kernel on a single MI300X (`gfx942`) or MI355X (`gfx950`). The workload
still submits its usual arguments, synchronization, setup kernels and
output checks. The runtime replaces each submitted kernel with the exact
clocked entry from the hardware run. The default timing reports and release
calibration continue to use their existing measurements.

## Prepare one configuration

Use a trusted `gpu_benchmarks` wave-clock-v1 archive. Preserve the object
directory containing each instrumented `.hsaco`, its `.json` metadata and
the `<source>-<descriptor>-<generator>.idx` file. Use the exact unmodified
source ELF that the sample embeds when preparing the hardware run. A build
from the same source code can have a different ELF hash.

Create one manifest for one run of the application. This example shows the
shape for a single `bare` dispatch. Replace both placeholders with the actual
lowercase 64-digit SHA-256 values and use the recorded argument placement.

```json
{
  "abi": "wave-clock-v1",
  "arch": "gfx942",
  "objects": "objects",
  "launches": [
    {
      "kernel_symbol": "bare",
      "grid": [64, 64, 1],
      "workgroup": [16, 16, 1],
      "source_sha256": "<source ELF SHA-256>",
      "object_sha256": "<instrumented ELF SHA-256>",
      "private_segment_size": 0,
      "group_segment_size": 0,
      "kernarg_storage": "cpu-fine-kernarg",
      "wave_log_storage": "gpu-coarse"
    }
  ]
}
```

- Relative object paths resolve from the manifest directory.
- Copy `wave_log_storage` from each measured launch. The value
  `gpu-coarse` must agree with the object's JSON metadata. Placement is
  independent of `kernarg_storage`. Older runs omit this launch field and
  their object metadata specifies `cpu-fine-grained-kernarg`. A run cannot
  mix the two placements, even if the instrumented ELF hashes match.
- List every application kernel in submission order, including primers.
  Repeat a row for each repetition of the same kernel in the program.
  A separate hardware measurement repetition is a separate run.
- Use exact ELF symbols, including C++ mangling. Grid dimensions count
  work-items. Workgroup dimensions count work-items per group. Segment
  sizes are the dispatch packet values in bytes, including dynamic LDS.
- Exclude DMA and internal host-copy helpers. `EnqueueMemCopyD2D` submits
  a regular `LaunchKernel` command, so each device-to-device copy needs a
  matching manifest row and a compatible instrumented image of that exact
  copy kernel. An unmatched launch or a missing image fails replay.

Run the corresponding sample in a clean working directory. From the root
of this repository the preceding example uses

```sh
go run ./amd/samples/dispatch_variants -gpu=mi300x -timing -verify \
    -variant=bare -launch-count=1 -grid-side=4 -block-side=16 \
    -wave-clock=run.json
```

## Read the measurement

On success `wave-clock.json` contains the ABI, architecture and ordered
`launches`. Each row repeats its input fields and adds a one-based
`ordinal` and integer `duration_ns`. The sample refuses to overwrite an
existing report. Require exit status zero and a complete report before
comparing to the corresponding measured launch. The optional
`-report-kernel-dispatches` SQLite report measures the full CP interval
separately.

Each wave reads the same 100 MHz counter at both probe sites. The timing
CU samples simulation time, in picoseconds divided by 10,000, when the
scalar unit executes `S_MEMREALTIME`. Scalar writeback retires the read
before the next instruction. This models the counter defined in the AMD
CDNA3 ISA §8.2.5 and CDNA4 ISA p. 81. It makes no separate latency
assumption for the clock read.

The runtime supplies the original arguments and the aligned 32-byte
wave-clock-v1 trailer. The encoded workload arguments, including any
explicitly supplied hidden fields, must fit in the archive's `copy_size`
bytes. The runtime zero-fills any unused space.

Each launch owns a zeroed 16-byte slot per wave on its queue's physical
GPU. Legacy runs place the slots in CPU memory. Recycled GPU allocations
use the driver's coherent upload path to clear stale records. The GPU writes
one start/end pair into each slot. The CDNA command processor publishes the
writes through private L2 and the write-through MALL at completion. For an
explicit no-release packet, replay models the collector's separate release
barrier at the end of that dispatch, leaving the packet itself unchanged.
Replay reduces the published records directly without a readback kernel or
a timed host copy.

The runtime rejects missing, reversed or overflowing records and a
nonpositive overall span.
It reports `10 × (max(end) − min(start))` ns and releases the scratch
buffer. The report contains no per-wave logs. A saved simulation includes
the replay position, validated code and pending launch buffers.

## Linked read-only data

In a linked wave-clock-v1 archive, the instrumented entry starts exactly
256 bytes before the source entry, including when a preload prologue is
present. The body retains its virtual address. A source loaded with linked
data must have the same `.rodata` address and size as the archive. Replay
preserves the relative placement of code and tables for PC-relative loads.

The generator enumerates eligible read-only objects in both `.symtab` and
`.dynsym`. The archive's `constant_ranges` and the trailing address and size
pairs in its index must list all those ranges in sorted, disjoint order.
Missing ranges abort replay. Kernel descriptors are protected. Standalone
library images must be self-contained and contain no linked tables.

For synchronous symbol initialization, use
`insts.LoadCDNAKernelWithReadOnlyData` with one `ReadOnlyConstant` per
write. Each launch starts with the archived image. Replay aborts if a
symbol name (including case), virtual address or full symbol size differs.
A zero-length prefix still undergoes these checks and changes no bytes.
All bytes outside the written prefixes come from the archived image.
Other entries in the same ELF may use the ordinary text loader. Checkpoints
preserve the archived image, its validated symbol ranges and pending uploads.

## Limits

Only uniform positive grids, at most 1,024 work-items per group and
at most 2 GiB of wave records per launch are supported. A final partial
wave is allowed. The argument allocation follows the recorded CPU or GPU
owner. Fine/coarse grain and optional pool flags are retained as metadata.
MGPUSim uses the platform's existing memory paths for each owner.

Both targets validate the image's preload metadata. The dispatcher skips
the 256-byte compatibility prologue only for a supported CDNA3 preload.
On gfx950 the dispatcher still executes the software prologue.

Each instrumented image is valid for one selected entry. That entry must be
unmodified and self-contained apart from the linked tables described
above. Calls into other entries in a shared image are unsupported.
The `code_fetch_latency` option `-warmer-image` redirects the warmer to its
last instruction, so this mode cannot replay an archived full kernel.
Each selected entry uses its own instrumented image, which repeated
dispatches reuse.

Archives with linked constants must be fully resolved. For those archives
the loader rejects writable global objects (except HIP's one-byte
`__hip_cuid_` marker in `.bss`) and ELF relocation sections of type
`SHT_REL` or `SHT_RELA`. For text-only replay the selected entry must be
self-contained. Unrelated sections used by other entries can remain in the
ELF. Replay does not load those sections or apply their relocations.

Asynchronous symbol updates and private scratch are unsupported. Different
source builds, layouts, targets, launch counts and resource requirements
are rejected. No image is rebuilt and there is no fallback to a different
timer or binary.

## Compare individual waves

For MI300X Empty Kernel the HIP collector can use the image with two kernel
symbols even for one launch. The benchmark selects that embedded HIP image
only when its source SHA-256 matches the manifest. Single-symbol archives
and direct AQL dispatch retain the standalone image. Image, kernel and
launch validation still run on every submission.

To diagnose a replay add `-report-wave-clock -report-workgroup-placement`.
The first flag streams the raw pairs into SQLite table `mgpusim_wave_clock`
as each dispatch completes. With both flags the placement table adds
`Ordinal`, the submission index from the replay. An ordinal of zero marks
an internal dispatch outside the manifest. Ordinals distinguish launches
that reused a packet address. The default `wave-clock.json` is unchanged.

```sql
SELECT w.Ordinal, w.X, w.Y, w.Z, w.Wave, p.CU,
       (w.BeginTick - MIN(w.BeginTick) OVER (PARTITION BY w.Ordinal)) * 10 AS start_ns,
       (MAX(w.EndTick) OVER (PARTITION BY w.Ordinal) -
        MIN(w.BeginTick) OVER (PARTITION BY w.Ordinal)) * 10 AS span_ns
FROM mgpusim_wave_clock w
JOIN mgpusim_workgroup_placement p USING (Ordinal, X, Y, Z)
ORDER BY w.Ordinal, w.Z, w.Y, w.X, w.Wave;
```

Check for missing or duplicate rows before scoring. Launch ordinals start
at one, coordinates and waves within a group at zero. Use the same ELF and
synchronization on both sides. For each hardware repetition first compute
the relative starts and span independently. Pair the simulated wave with
the median start at its exact launch, work-group and wave position. The
Empty Kernel target requires an absolute error at most 2% of that launch's
median hardware span for every wave, including waves with zero start.
A 10 ns tick can exceed the entire tolerance. Report hardware repeatability
separately and require exact group placement against an independent hardware
probe.

This criterion can be unattainable for a single deterministic replay.
If the earliest wave changes across repetitions, every position's median
can be positive. In a ten-run MI300X probe of 64 groups of 128 threads
(three A launches, agent fences, synchronization after each launch), the
third launch had a 525 ns median span and a minimum position median of
70 ns. Any replay has at least one zero offset, so at least one wave
must exceed the 10.5 ns bound. Keep these failures in the report.

See [CDNA placement](cdna-hws.md) for initial cursors and the
optional XCD delay model. Neither raw trace is required for default replay.

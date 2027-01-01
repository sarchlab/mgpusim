# Replaying AMD wave clocks

Build the sample with `-tags calibration` and run with
`-wave-clock=run.json -timing -verify` to replay a measurement on a single
MI300X (`gfx942`) or MI355X (`gfx950`). Ordinary sample builds have no
`-wave-clock` flag or dependency on `amd/calibration`. The workload still
uses its usual arguments, synchronization, setup kernels and output checks.
MI300X release and preview runs now use the [hardware-clock baseline](../gpu_perf_scripts/calibration/release/README.md#mi300x-hardware-clock-baseline).
The archived v1.4 reference and MI355X still use dispatch intervals.
To reproduce the timing settings of a release or preview task, also pass
[`-calibration-mode`](cdna-calibration-mode.md). The build tag and the
clock manifest leave these settings unchanged.

The calibration build registers an Akita hook on the AMD runtime when a
manifest is supplied. At `HookPosBeforeKernelLaunch`, the hook checks the
image identity and replaces a private copy of the code and arguments with
the archived instrumented entry and its matching parameter layout. After
code placement, the hook's argument finalizer allocates the timestamp
buffer and fills its address before the runtime stages arguments and SGPR
preloads. At `HookPosKernelCompleted`, the hook checks the published wave
records and releases its buffer. No additional host sync is inserted.

## Prepare one configuration

Use a trusted `gpu_benchmarks` wave-clock-v1 archive. Preserve the object
directory containing each instrumented `.hsaco`, its `.json` metadata and
the `<source>-<descriptor>-<generator>.idx` file. Use the exact unmodified
source ELF measured on hardware. The MI300X release worker reconstructs
that source from a pinned input when it differs from the embedded one. A build
from the same source code can have a different ELF hash.

For measured-source rebinding, pass an explicit `-gpu=mi300x` as well as
`-wave-clock`. The worker sets `MGPUSIM_CLOCK_BINDINGS` to the path of a
case-local JSON map from the pinned SHA-256 to the measured source SHA-256.
The corresponding `<measured-sha256>.co` lives beside the map. Cases
whose source is unchanged need no binding.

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

Run the corresponding sample. From the root
of this repository the preceding example uses

```sh
go run -tags calibration ./amd/samples/dispatch_variants -gpu=mi300x -timing -verify \
    -variant=bare -launch-count=1 -grid-side=4 -block-side=16 \
    -wave-clock=run.json -metric-file-name=measurement
```

## Read the measurement

On a verified run, Akita's DataRecorder writes one row per application
launch to `mgpusim$kernel_wave_spans` in the existing simulation database.
The example uses `measurement.sqlite3`. Use a fresh output name since
`-metric-file-name` replaces an existing database. The input manifest
remains JSON. There is no separate JSON result file.

```sql
SELECT LaunchID, Kernel, BeginTick, EndTick, DurationNS, ObjectSHA256
FROM "mgpusim$kernel_wave_spans"
ORDER BY LaunchID;
```

`LaunchID` starts at 1 and follows submission across all queues, including
repeated launches and primers. Completion may occur out of order. Each
row carries `ABI`, `Arch`, `SourceSHA256`, `ObjectSHA256`, `Kernel`,
`GridX/Y/Z`, `GroupX/Y/Z` (three columns each), `PrivateSegmentSize`,
`GroupSegmentSize`, `KernargStorage` and `WaveLogStorage`. The last field
is empty for legacy CPU logs. Check the process exit status, row count
and identities before comparing against hardware. The optional
`-report-kernel-dispatches` table measures the full CP interval separately.

Each wave reads the same 100 MHz counter at both probe sites. The timing
CU samples simulation time, in picoseconds divided by 10,000, when the
scalar unit executes `S_MEMREALTIME`. Scalar writeback retires the read
before the next instruction. This models the counter defined in the AMD
CDNA3 ISA §8.2.5 and CDNA4 ISA p. 81. It makes no separate latency
assumption for the clock read.

The hook supplies the original arguments and the aligned 32-byte
wave-clock-v1 trailer. The encoded workload arguments, including any
explicitly supplied hidden fields, must fit in the archive's `copy_size`
bytes. The hook zero-fills any unused space.

The trailer's reserved final word remains zero, so XOR with a stamp is
neutral on images that support it. Replay retains zero initialization
for missing-record detection, including for collectors that skip this
initialization on hardware. This can affect launch timing on recycled pages.

Each launch owns a zeroed 16-byte slot per wave on its queue's physical
GPU. Legacy runs place the slots in CPU memory. Recycled GPU allocations
use the driver's coherent upload path to clear stale records. The GPU writes
one start/end pair into each slot. The CDNA command processor publishes the
writes through private L2 and the write-through MALL at completion. For an
explicit no-release packet, replay models the collector's separate release
barrier at the end of that dispatch, leaving the packet itself unchanged.
Replay reduces the published records directly without a readback kernel or
a timed host copy.

The hook rejects missing, reversed or overflowing records and a
nonpositive overall span.
It reports `10 × (max(end) − min(start))` ns and releases the scratch
buffer. The report contains no per-wave logs. A saved simulation includes
the replay position, validated code and pending launch buffers in a
separate Akita checkpoint resource. Rebuild with the same calibration
configuration before loading a checkpoint.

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

For MI300X Empty Kernel, the HIP collector uses the two-symbol image even
for one launch. Selecting `-stream-index=2` or `-stream-index=4` creates
eight queues and launches on the corresponding queue. A legacy replay
without a stream index can select the HIP image by its source SHA-256.
Single-symbol archives and direct AQL dispatch retain the standalone image.
The launch hook checks the source, instrumented object and launch metadata
on every submission.

Add `-report-wave-clock -report-workgroup-placement` to the calibration
command to diagnose placement. The first flag streams raw pairs to
`mgpusim$wave_clock` as each dispatch completes. With both flags the
placement table includes the same `LaunchID` as `mgpusim$kernel_wave_spans`.
The ID distinguishes launches that reuse a packet address. Internal
dispatches have ID zero. Treat raw traces as diagnostics and use them
only after the process succeeds and publishes all expected spans.

```sql
SELECT w.LaunchID, w.X, w.Y, w.Z, w.Wave, p.CU,
       (w.BeginTick - MIN(w.BeginTick) OVER (PARTITION BY w.LaunchID)) * 10 AS start_ns,
       (MAX(w.EndTick) OVER (PARTITION BY w.LaunchID) -
        MIN(w.BeginTick) OVER (PARTITION BY w.LaunchID)) * 10 AS span_ns
FROM "mgpusim$wave_clock" w
JOIN mgpusim_workgroup_placement p USING (LaunchID, X, Y, Z)
ORDER BY w.LaunchID, w.Z, w.Y, w.X, w.Wave;
```

Check for missing or duplicate rows before scoring. Launch IDs start at
one. Coordinates and wave indices within a group start at zero. Use the
same ELF and synchronization on both sides. Check exact group placement
against an independent hardware probe. For each hardware repetition,
compute the relative starts and span independently. Pair each simulated
wave with the median start at its exact launch, work-group and wave
position. Report hardware repeatability alongside the observed errors.

The original experiment tested a 2% bound on every wave's start error
relative to the launch's median hardware span. We retired this bound.
A deterministic simulation always has at least one wave at zero, but the
earliest wave can change across hardware repetitions. In a ten-run MI300X
probe of 64 groups of 128 threads (three A launches, agent fences, sync
after each launch), the third launch had a 525 ns median span. Even the
smallest position median was 70 ns. At least one wave therefore missed the
10.5 ns bound regardless of how the simulator scheduled it.

See [CDNA placement](cdna-hws.md) for initial cursors, the optional XCD
delay model and observed regressions. Default replay requires only the
verified launch spans.

# L2 set-index probe

One active lane issues dependent `global_load_dword nt` instructions. Each
load returns the byte offset of the next load. The ring closes after all
selected lines. The kernel stores both the final offset and the sum of the
loaded offsets modulo 2³². Use `-verify` to check both.

```bash
go run ./amd/samples/l2_index_probe -arch=cdna3 -gpu=mi300x -timing \
    -kernel-only-tracing -report-kernel-dispatches -disable-rtm -verify \
    -pattern=xor -layout=tile -base-count=17
```

The sweep crosses 1–24 bases with three layouts and three address patterns.
A base at index `i` starts at `start + 2048*(128*i + low)` bytes. In the
default MI300X model 2,048 bytes step over all 16 slices, and each slice
has 128 sets of 16 ways. With contiguous physical memory aligned to 8 MiB,
the following patterns make different predictions.

| Pattern | Low offset for single | Low offset for tiles | Expected conflict above 16 bases |
| --- | --- | --- | --- |
| modulo | 0 | 0 | Low seven slice-local index bits |
| xor | i | i rounded down to even | XOR of seven-bit slice-local chunks |
| spread | 2i | 2i | Neither mapping |

`single` visits one line per base for 2,049 loads. `tile` and
`tile_shifted` visit all 32 lines in each 4 KiB tile for 8,193 loads.
The walk visits line zero of every base, then line one of every base,
and so on. Each tile covers two adjacent index values per slice. The
shifted variant adds 128 KiB to every address. Other variants start at
zero. All walks include the first traversal.

GPU Benchmarks and the sample both align the virtual buffer inside a
16 MiB allocation and upload the full 8 MiB. With the default MI300X
timing allocator in a fresh simulation, the sample reserves the host upload buffer
and then a CPU gap calculated from the GPU page table pool and the next
virtual address. This 6 MiB gap aligns the first GPU virtual and physical
pages together, without copying padding. The starting VA is 16 MiB and the PA is 4 GiB + 16 MiB. Changing page
sizes or allocation order can change these addresses. A hardware virtual
address alone cannot establish the physical placement or slice routing.
A slowdown is evidence for a mapping only in combination with the controls
and cache counters. The probe does not change cache indexing.

## Fixed-VA placement sweep

The companion [l2_index_placement](https://github.com/sarchlab/gpu_benchmarks/tree/71ddf4860dcbb538513e1c7db45ce7dc9ed75d64/tier1/l2_index_placement/hip)
uses the same kernel. It crosses the two tiled layouts with the hardware
labels `fast` and `slow`, at 56–80, 96, 112 and 128 bases (112 cases).
The ring uses the XOR offsets above and takes 65,537 dependent loads.

On the GPU each layout and repetition gets a new 128 MiB allocation.
The host maps a fixed 64 MiB virtual window onto each of 32 backing
offsets, in steps of 2 MiB. Three short scout walks at 128 bases select
the minimum and maximum median host time before collecting target times.
Both selected slots stay fixed across the entire base-count sweep.
Labels describe the scouts. The measured target curves can overlap.

Supply the recorded slot to replay a window. For example, exercise slot
8 with either label and verify that the simulator gives the same duration.

```bash
go run ./amd/samples/l2_index_probe -arch=cdna3 -gpu=mi300x -timing \
    -kernel-only-tracing -report-kernel-dispatches -disable-rtm -verify \
    -pattern=xor -layout=tile -base-count=128 -placement=slow -slot=8
```

The sample reserves a GPU prefix to align a contiguous backing to 64 MiB.
Host padding shifts the backing's virtual start so the target VA stays
fixed. On a fresh default MI300X simulation the target VA is 192 MiB and
the PA is 4 GiB + 64 MiB + slot × 2 MiB. The host copies the full 64 MiB
in ascending 2 MiB chunks and launches the target once. Scouting, VMM
remapping and GPU clock warming only run on hardware. The slot reproduces
a relative offset within a backing. Physical frame numbers, continuity
and cache placement on the real GPU remain unknown.

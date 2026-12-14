# rocPRIM device algorithms on MI300X

The [64 configurations](cases.tsv) match
[GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/389cc100f4950bb445e4e6ac3403829419372acd/tier3/rocprim).
Each of four series sweeps 16 sizes from 32 to 32,768 unsigned 32-bit
elements, including neighbors of common power-of-two boundaries.

| Operation | Output |
|---|---|
| reduce | Sum modulo 2³² |
| inclusive_scan | All inclusive prefix sums modulo 2³² |
| radix_sort_keys | Keys in ascending order, sorting all 32 bits |
| histogram_even | 256 counters for input values from 0 to 255 |

The input uses the same physical-index hash as the other library hosts.
The histogram uses the low byte. Output is initially all ones and scratch
is initially zero. Each case retains one scratch allocation across the
entire dispatch sequence. Verification compares every output word to an
independent CPU calculation.

## Run

Install the [repository prerequisites](../../../README.md) and run the
following from the repository root.

```sh
export ROCPRIM_CATALOG="$(mktemp -d)"
curl -fsSL --retry 3 -o "$ROCPRIM_CATALOG/images.tar.gz" \
  https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/rocprim-10.2-gfx942.tar.gz
echo "cb20624bc47592b99eef27aadccbc965b1ee012055e2731e6d5383500771d1c9  $ROCPRIM_CATALOG/images.tar.gz" | shasum -a 256 -c -
tar -xzf "$ROCPRIM_CATALOG/images.tar.gz" -C "$ROCPRIM_CATALOG"
go test ./amd/benchmarks/rocprim -count=1
go build -o /tmp/rocprim ./amd/samples/rocprim
/tmp/rocprim -gpu mi300x -arch cdna3 -verify -operation reduce -size 4096
/tmp/rocprim -gpu mi300x -arch cdna3 -verify -timing -disable-rtm -operation inclusive_scan -size 1024
```

## Release calibration

The release schedules one 5.5-hour job per series. The reference uses the
median duration for each launch position over seven verified rocprofv3
kernel traces per case after vector-add warmup with a requested core
frequency of 1,680 MHz. To rebuild it from the hardware collector output:

```sh
python3 gpu_perf_scripts/calibration/release/build_rocprim_reference.py \
  --revision 389cc100f4950bb445e4e6ac3403829419372acd --dispatches measurements.jsonl \
  --output gpu_perf_scripts/calibration/release/mi300x-rocprim.json.gz
```

## Dispatches and timing limits

The embedded selection catalog records 109 launches from one gfx942
code object extracted from the hardware executable. Each entry binds
the ELF symbol, geometry, scalar arguments and the offsets of pointers
relative to input, output and workspace. The catalog omits process
addresses and zeros unused closure padding. The four kernels with a
hidden launch segment have dimensions pre-encoded from their grid and
workgroup. The manifest test rebuilds and checks these dimensions. Two independent diagnostics gave the same relocated arguments.

The simulator orders global atomic adds and aligned pairs of SC1 global
dwords through its shared coherent service. In the prefix scan one
workgroup can poll a value and its readiness flag while another
publishes them. A full 64-bit pair is one request. These requests
bypass per-XCD caches and issue lane by lane. This approximates the
timing of contended operations. Ordinary vector memory traffic and
unaligned SC1 pairs retain their existing paths.


A wave drains earlier vector accesses before issuing a global atomic
add or SC1 pair and waits for an ordered operation to complete before
issuing more vector memory instructions. This preserves partial
`vmcnt` waits across the separate response paths. The alignment check
happens after issue, so even an unaligned SC1 pair can wait at issue.

The shared service orders **all** GLOBAL atomic adds, including those
without SC1. It does not snoop the XCD caches. Mixing ordinary cached
and ordered operations on the same bytes can expose stale or dirty
cache lines. This limitation also applies across launches if the L2
retains a copy. The prefix scan uses aligned SC1 pairs for exchanging
the ready flag and payload between workgroups.

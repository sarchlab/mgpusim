# MI300X instruction and memory diagnostics

Each sample issues a single dispatch of a hand-written gfx942 kernel. Run
from the MGPUSim root with `-timing -verify -report-kernel-dispatches`.
The examples use the default MI300X device.

| Sample | Example arguments | What changes across a series |
|---|---|---|
| `instruction_fetch_interference` | `-interferer-state=cold -num-waves=4 -probe-iterations=64` | Trips around a short probe loop |
| `memory_return_interference` | `-mode=wave -path=vector -num-waves=2 -probe-lane=32 -probe-loads=64 -interferer-state=cold` | Serial or independent loads per probe |
| `scalar_atomic_service` | `-operation=dec -num-blocks=1152 -sectors=4 -start-sector=2 -spacing-sectors=1 -spread=1 -iterations=8` | Operations, each followed by a wait |
| `scalar_polling` | `-init=store -num-blocks=32 -sectors=2 -iterations=8` | Coherent scalar loads, each followed by a wait |
| `mfma_issue` | `-dtype=fp8 -num-waves=4 -chains=4 -instructions=1024` | MFMA instructions per wave |

For example, compare the two fetch conditions at the same probe length.

```sh
for state in hot cold; do
  go run ./amd/samples/instruction_fetch_interference -timing -verify \
    -report-kernel-dispatches -metric-file-name="fetch-$state" \
    -interferer-state="$state" -num-waves=4 -probe-iterations=64
done
```

**Fetch interference.** Wave 0 traverses the measured chain or a separate
copy as a conditioner. The probe waves each execute one warm-up iteration.
After a barrier, wave 0 traverses the same 16 targets in both cases while
the others run the requested number of probe iterations. Check the per-wave
tags and visit counts. Compare durations against the zero-iteration controls
at fixed wave count. The entire dispatch includes conditioning. A curve alone
cannot establish cache residency or a physical response ordering structure.

**Scalar service and polling.** Each workgroup has one wave. Groups of
16 waves cycle through 64-byte sectors. They share a word or use consecutive
words in each sector. Compare a scalar decrement, a scalar load and a
single-lane vector atomic addition of −1. The address check covers every
wave. Decrements can complete in any order, so check their returned sums per
address together with every final word. In the polling experiment the
initializing store or decrement uses a private word per wave. The clean
case performs no GPU-side update. The store changes the host seed by one
to make a missing write observable.

**Matrix issue.** All input elements are one. Each MFMA adds 16 (FP16 or
BF16) or 32 (FP8) to each of its FP32 accumulator elements. Compare one
dependent chain with four interleaved chains at fixed wave count. Fit
dispatch duration against instruction count for each series. The slope
includes loop and scheduling overhead, and several waves can compete for
the same issue resources.

See the [release calibration guide](../../../../gpu_perf_scripts/calibration/release/README.md#gfx942-diagnostics)
for the hardware collection, source pin and object checks for those four probes.

## Memory return interference

Can a short load complete while another load waits for data? Compare the
extra time for disjoint priming (`cold`) versus same-chain priming (`hot`)
as probe length changes. Both conditions traverse 16 links before the
measured accesses. Scalar tests use ordinary scalar loads without lane
selection. Vector tests hold addresses fixed while changing the active lane.

| Mode | Placement | Comparison |
|---|---|---|
| `wave` | 2, 4, 8 or 16 waves in one workgroup | After a barrier, wave 0 chases 16 links. Each other wave repeatedly reads its own warm word and waits after every load. At two vector waves compare probe lanes 0, 1, 4, 16 and 32. |
| `burst` | One vector wave | Issue one older load on lane 0 and up to 14 younger loads on lane 0 or 1. Wait once for the whole wave. |
| `group` | Two one-wave workgroups | Compare the serial probes across workgroups. The probe group traverses a third chain before starting. The groups do not synchronize with each other. |

For example, compare the same lane and a different lane in the second
wave. Include zero loads to isolate the cost of the extra probe work.

```sh
for loads in 0 64; do
  for lane in 0 32; do
    for state in hot cold; do
      go run ./amd/samples/memory_return_interference -timing -verify \
        -report-kernel-dispatches -metric-file-name="return-$loads-$lane-$state" \
        -probe-lane="$lane" -interferer-state="$state" -probe-loads="$loads"
    done
  done
done
```

The final wait in the burst test hides individual completion times. Two
workgroups also do not guarantee different CUs or concurrent execution.
Check the separate hardware placement records for CU, XCD and overlapping
intervals before drawing conclusions about sharing across CUs. The
simulator runs only the uninstrumented kernels.

The [MI300X release plan](../../../../gpu_perf_scripts/calibration/release/README.md#memory-return-interference)
includes 320 configurations in 32 series.

To reproduce the embedded object, use [GPU Benchmarks at
`8645a543`](https://github.com/sarchlab/gpu_benchmarks/tree/8645a5439fb5285ed02327e8106358910c735523/tier1/memory_return_interference/hip)
with [ROCm 10.2.0](../../../../docs/gfx942-kernel-build.md). Run these
commands in the GPU Benchmarks root.

```sh
make -B -C tier1/memory_return_interference/hip PLATFORM=rocm \
  ROCM_PATH=/opt/rocm/core-10.2 memory_return_interference.hsaco
sha256sum tier1/memory_return_interference/hip/memory_return_interference.hsaco
python3 scripts/gfx942_diagnostics.py manifest --benchmark memory_return_interference
```

The SHA-256 of the linked image is
`60d9b31d945761ab278abc7384c63592a20369a9d7b8b43c100fd861f0562d93`.

# Dispatch variants on MI300X

Run a single gfx942 kernel repeatedly on one queue. Each invocation uses a
fresh process. The runner drains the queue after each launch, matching the
HIP event wait in the [hardware benchmark](https://github.com/sarchlab/gpu_benchmarks/tree/90129ba03eedbaa2922a16f465239742635d8d32/tier1/dispatch_variants/hip).
For example, from the repository root:

```sh
go run ./amd/samples/dispatch_variants -arch=cdna3 -gpu=mi300x -timing \
  -kernel-only-tracing -report-kernel-dispatches -metric-file-name=timing \
  -disable-rtm -verify -variant=arg_only -launch-count=16 -grid-side=4 -block-side=16
```

The scaling parameter is `launch_count` (1, 16, 256 or 4096). Calibration
uses a square grid of 4 × 4 work-groups, each with 16 × 16 threads.
Direct experiments may set grid side from 1 to 16 and block side from
1 to 32. Their product must be at least 3.

| Variant | Argument bytes | Work |
|---|---:|---|
| `bare` | 0 | End immediately |
| `unused_args` | 20 | Pass two pointers and a side length, then end |
| `same_end` | 280 | Include implicit fields, then end |
| `cp_end` | 280 | Request the five explicit dwords in SGPRs, then end |
| `one_read` | 280 | Load the side length, wait, then end |
| `arg_only` | 280 | Load group sizes, side length and both pointers, then wait |
| `stencil2d_kernel` | 280 | Run the nine-point Stencil2D body |

The sample uploads a deterministic array and a zero array. It swaps the
two device pointers after each launch, even for controls that leave both
buffers unchanged. Verification reads both buffers and checks untouched
cells bitwise. Only stencil interior cells written by the kernel use an
absolute tolerance of 1e-5. The original input remains untouched after a
single stencil launch. No Vector Add warmup runs.

The [release reference](../../../gpu_perf_scripts/calibration/release/README.md#dispatch-variants)
compares each simulated dispatch with the corresponding rocprofv3
duration. Its chart sums those times per configuration. Setup copies,
verification copies, HIP event elapsed times and host gaps are excluded.

## Rebuild the measured gfx942 object

Use ROCm 10.2.0 and the pinned assembly from GPU Benchmarks. From a
checkout of that repository at `90129ba03eedbaa2922a16f465239742635d8d32`,
with `MGPUSIM` pointing to the simulator checkout, run:

```sh
cd tier1/dispatch_variants/hip
make -B PLATFORM=rocm all check-isa
echo "d63b4533e9d72ad95b1b1be2c56c735f208ddebf83dcd31699090b683fc0f3e0  dispatch_variants.hsaco" | sha256sum -c - &&
  cp dispatch_variants.hsaco "$MGPUSIM/amd/benchmarks/microbench/dispatchvariants/"
```

The sample embeds this exact object and selects the requested symbol.
The release reference builder checks its digest against the captured
provenance before reducing the measured dispatches.

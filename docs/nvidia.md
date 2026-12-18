# NVIDIA trace collection and simulation

MGPUSim replays SASS instructions recorded by the [Accel-Sim NVBit tracer](https://github.com/accel-sim/accel-sim-framework).
The simulator models thread block dispatch, warp scheduling, execution pipelines,
a shared L1 per SM, L2 banks and DRAM. Replay uses the recorded instruction
stream and addresses. Collect a fresh trace when a change affects control flow or data accesses.

## Replay the bundled example

Run from the repository root with Go 1.27 or newer. No CUDA installation is required for replay.

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd -kernel-times times.json
```

The trace contains two thread blocks from a Vector Add launch. Use it to check
the command and JSON output. Its timing covers only the excerpt.

## Timing accuracy

The [H100 PCIe calibration](https://github.com/sarchlab/mgpusim/pull/501) compared
922 configurations across 85 benchmarks with hardware measurements.
The reported median symmetric error was 19.9% and the mean was 60.2%.
Check the workload and instruction mix before using those numbers for a new experiment.

- The H100 calibration treats `HMMA`, `HGMMA` and `DMMA` as one-cycle approximations. TMA copies take one cycle and generate no memory traffic.
- Global atomic contention and instruction caches are outside the current model.
- The A100 preset derives from the H100 configuration and has no separate hardware calibration.

## Layout

Paths in this section are relative to [nvidia/](../nvidia/).

| Path | What it is |
| --- | --- |
| `nvidia.go` | The simulator command (`go run ./nvidia`). |
| `tracecollector/` | Runs a CUDA program under the NVBit tracer (trace) and under Nsight Compute (profile of the real GPU). |
| `benchmarks/` | CUDA host programs for benchmarks whose kernels live in `amd/benchmarks`. |
| `trace/` | Reader for `kernelslist.g` and `.traceg` files. |
| `platform/` | H100 and A100 configurations. |
| `driver/`, `gpu/`, `sm/`, `smsp/`, `message/` | The simulated components. |
| `runner/`, `benchmark/` | Load a trace, build the platform, run the simulation. |

### CUDA benchmark kernels

Each CUDA host program in `benchmarks/` includes a kernel source under
`benchmarks/kernels/`. These files preserve the kernel interfaces that the host
programs use. They are copies of their AMD sources at MGPUSim commit
`31ca066fb44b8a6c5997409936d0e8778a1ef805`. The shim in
`benchmarks/include/hip/hip_runtime.h` maps HIP names such as `hipThreadIdx_x`
and `hipBlockIdx_x` to CUDA.

| Suite | Benchmarks |
| --- | --- |
| PolyBench/GPU (13) | [`atax`](../nvidia/benchmarks/polybench/atax/SOURCE.md), [`bicg`](../nvidia/benchmarks/polybench/bicg/SOURCE.md), [`conv2d`](../nvidia/benchmarks/polybench/conv2d/SOURCE.md), [`conv3d`](../nvidia/benchmarks/polybench/conv3d/SOURCE.md), [`correlation`](../nvidia/benchmarks/polybench/correlation/SOURCE.md), [`fdtd2d`](../nvidia/benchmarks/polybench/fdtd2d/SOURCE.md), [`gemm`](../nvidia/benchmarks/polybench/gemm/SOURCE.md), [`gramschmidt`](../nvidia/benchmarks/polybench/gramschmidt/SOURCE.md), [`jacobi2d`](../nvidia/benchmarks/polybench/jacobi2d/SOURCE.md), [`mvt`](../nvidia/benchmarks/polybench/mvt/SOURCE.md), [`syr2k`](../nvidia/benchmarks/polybench/syr2k/SOURCE.md), [`threemm`](../nvidia/benchmarks/polybench/threemm/SOURCE.md), [`twomm`](../nvidia/benchmarks/polybench/twomm/SOURCE.md) |
| Rodinia (9) | [`backprop`](../nvidia/benchmarks/rodinia/backprop/SOURCE.md), [`gaussian`](../nvidia/benchmarks/rodinia/gaussian/SOURCE.md), [`hotspot`](../nvidia/benchmarks/rodinia/hotspot/SOURCE.md), [`hotspot3d`](../nvidia/benchmarks/rodinia/hotspot3d/SOURCE.md), [`lavamd`](../nvidia/benchmarks/rodinia/lavamd/SOURCE.md), [`lud`](../nvidia/benchmarks/rodinia/lud/SOURCE.md), [`nw`](../nvidia/benchmarks/rodinia/nw/SOURCE.md), [`pathfinder`](../nvidia/benchmarks/rodinia/pathfinder/SOURCE.md), [`srad`](../nvidia/benchmarks/rodinia/srad/SOURCE.md) |

Each benchmark directory has a `SOURCE.md` with its kernel snapshot and
provenance, the version of the original Go host it follows, and its usage.

To add a benchmark, create `benchmarks/<suite>/<name>/<name>.cu` and place its
matching kernel under `benchmarks/kernels/<suite>/<name>/native/`. The
Makefile picks up new host programs automatically. To build against a
compatible kernel tree, use `make KERNEL_ROOT=<new path>`.

## Workflow

Build the simulator and replay traces wherever Go runs. Steps 2 to 4 require a Linux server with an NVIDIA GPU.

You need:

- Go (the version in the repository's `go.mod`; `go` downloads it on first use)
- On the GPU server: the CUDA toolkit (`nvcc`, and `ncu` for profiling), `make`, `git`, `xz`

All commands below run from the root of the mgpusim repository.

### 1. Build the simulator

```bash
go build -o nvidia/nvidia ./nvidia
./nvidia/nvidia -h
```

### 2. Build the CUDA benchmarks

```bash
make -C nvidia/benchmarks            # H100 (sm_90)
# make -C nvidia/benchmarks ARCH=sm_80   # A100
```

This creates one binary per benchmark, named `<suite>-<benchmark>`, in
`nvidia/benchmarks/bin/` (for example `bin/polybench-atax` and
`bin/rodinia-pathfinder`). `make -C nvidia/benchmarks list` prints the names,
and `make -C nvidia/benchmarks bin/polybench-gemm` builds just one. Each program checks its
own result. Run one natively to check the GPU and the build; it should print
`Passed!`:

```bash
./nvidia/benchmarks/bin/polybench-atax -x 256 -y 256
```

### 3. Get the Accel-Sim NVBit tracer (once per server)

You need two tools from Accel-Sim: the tracer `tracer_tool.so` and the
post-processor `post-traces-processing`. Either of these works:

- **Tools you already have.** If the server has the pair that mnt-collector used
  (its `lib/tracer_tool.so` and `lib/post-traces-processing`), use them.
- **Build them.** Clone Accel-Sim outside the mgpusim repository and build its
  tracer (see Accel-Sim's `util/tracer_nvbit/README.md` if the build fails):

  ```bash
  git clone -b dev https://github.com/accel-sim/accel-sim-framework.git ~/accel-sim-framework
  cd ~/accel-sim-framework/util/tracer_nvbit
  export CUDA_INSTALL_PATH=/usr/local/cuda   # adjust to your CUDA install
  ./install_nvbit.sh
  make
  cd -
  ```

Point the trace collector at the two tools, for example:

```bash
export TRACER_TOOL=~/accel-sim-framework/util/tracer_nvbit/tracer_tool/tracer_tool.so
export TRACE_PROCESSOR=~/accel-sim-framework/util/tracer_nvbit/tracer_tool/traces-processing/post-traces-processing
```

Older and newer tracer builds differ in file names and formats. The trace
collector handles both:

| | Older builds (e.g., mnt-collector's) | Newer builds (`dev` branch) |
| --- | --- | --- |
| Raw kernel list | `traces/kernelslist` | `traces/kernelslist_ctx_<ctx>` |
| Trace version | 5 | 6 (adds register values; the collector sets `ALLOW_REG_VAL_TRACING=0` to get 5) |
| Post-processor output | `.traceg` (text) | `.tracez` unless given `--text` (the collector reruns it with `--text`) |

The simulator reads version 5 and version 6 `.traceg` files.

### 4. Collect a trace and a profile

```bash
go run ./nvidia/tracecollector -out nvidia/traces/atax-256 -- \
    nvidia/benchmarks/bin/polybench-atax -x 256 -y 256

go run ./nvidia/tracecollector -out nvidia/traces/pathfinder-64x1024 -- \
    nvidia/benchmarks/bin/rodinia-pathfinder -rows 64 -cols 1024
```

`tracecollector` runs the program twice, because the NVBit tracer and Nsight
Compute cannot instrument the same run:

1. **Trace**: under the NVBit tracer, producing the trace that step 5
   simulates.
2. **Profile**: under Nsight Compute (`ncu`), measuring every kernel on the
   real GPU. This is the hardware number to compare the simulation with.

At the end it prints two reports, for example (atax on an H100):

```
# Trace Info
Status:         OK
Directory:      /home/enze/workspace/mgpusim/nvidia/traces/atax-256
Kernels:        2
Memory copies:  2
Trace size:     1.1156 MB (kernelslist.g and 2 .traceg files)
Simulate with:  ./nvidia/nvidia -trace-dir /home/enze/workspace/mgpusim/nvidia/traces/atax-256

# Profile Info
Status:         OK
Tool:           /usr/local/cuda-12.5/bin/ncu (Version 2025.2.1.0 (build 35987062) (public-release))
Kernels:        2
  ID   Kernel               Cycles    Duration (us)
  0    atax_kernel1          84814           77.504
  1    atax_kernel2         153149          139.904
Total cycles:   237963
Total duration: 217.408 us
Average clock:  1095 MHz (total cycles / total duration)
Saved:          /home/enze/workspace/mgpusim/nvidia/traces/atax-256/profile.txt, /home/enze/workspace/mgpusim/nvidia/traces/atax-256/profile_ncu.csv
```

- **Trace size** is the size of everything the simulator reads
  (`kernelslist.g` plus the `.traceg` files), with 1 MB = 10^6 bytes.
- **Cycles** come straight from ncu, as in mnt-collector: ncu's "Elapsed
  Cycles" (`gpc__cycles_elapsed.max`) for each kernel, so there is no
  conversion through the clock frequency. **Duration** is ncu's
  `gpu__time_duration.sum`. The average clock is only shown for reference.
  ncu only collects these two metrics, which keeps profiling fast.
- ncu locks the GPU clock to its base frequency while it profiles (its
  default `--clock-control base`), so the cycles are stable from run to run
  and the duration reflects the base clock rather than boost.
- The profile report is also saved as `profile.txt` in the output directory,
  and ncu's raw output as `profile_ncu.csv`.

**If profiling is not possible**, the trace is still collected and
`# Profile Info` says why, for example:

```
# Profile Info
Status:         Not available: ncu not found in PATH, /usr/local/cuda*/bin, or /opt/nvidia/nsight-compute; install Nsight Compute or pass -ncu <path>
```

Common reasons are: ncu is not installed or not found (pass `-ncu <path>`
or set `NCU`), no GPU is visible (checked with `nvidia-smi -L`), the user may
not read GPU performance counters (`ERR_NVGPUCTRPERM`, see below), or the
program failed. ncu's output of a failed profile is kept as
`profile_ncu_failed.log`, and it never replaces an earlier good `profile.txt`
or `profile_ncu.csv`.

#### Fixing `ERR_NVGPUCTRPERM` (no permission to read performance counters)

By default the NVIDIA driver lets only administrators read the GPU performance
counters that ncu needs, so profiling fails with:

```
Status:         Not available: ncu: ERR_NVGPUCTRPERM - The user does not have permission to access NVIDIA GPU Performance Counters ...
```

Check the setting; `1` means admins only, `0` means every user may profile:

```bash
grep RmProfilingAdminOnly /proc/driver/nvidia/params
```

To allow every user, reload the NVIDIA driver once with
`NVreg_RestrictProfilingToAdminUsers=0`. This needs `sudo` only for these two
commands; tracecollector itself then runs as a normal user.

```bash
sudo modprobe -r nvidia_uvm nvidia_drm nvidia_modeset nvidia
sudo modprobe nvidia NVreg_RestrictProfilingToAdminUsers=0
```

- Unloading the driver stops every program that uses the GPU, so check
  `nvidia-smi` first and make sure nobody else is using the server's GPUs.
- If `modprobe -r` says a module is in use, stop what holds it (the GPU
  programs listed by `nvidia-smi`, and `sudo systemctl stop nvidia-persistenced`
  if that service runs), then try again.
- The setting lasts until the next reboot. To keep it, add it to the driver
  options and rebuild the initramfs (Ubuntu/Debian shown), then reboot:

  ```bash
  echo 'options nvidia NVreg_RestrictProfilingToAdminUsers=0' | sudo tee /etc/modprobe.d/nvidia-profiling.conf
  sudo update-initramfs -u
  ```

Run `grep RmProfilingAdminOnly /proc/driver/nvidia/params` again; it should
print `0`. Then add the profile to an existing trace without tracing again:

```bash
go run ./nvidia/tracecollector -profile-only -out nvidia/traces/atax-256 -- \
    nvidia/benchmarks/bin/polybench-atax -x 256 -y 256
```

#### Collecting only the trace or only the profile

| Flag | Effect |
| --- | --- |
| `-trace-only` | Only collect the trace. `-tracer` and `-processor` are required. |
| `-profile-only` | Only profile. The tracer is not needed, and `-out` may already hold a trace, so you can add a profile to a trace collected earlier. Exits with status 1 if the profile is not available. |

#### What the trace run does

Without `-profile-only`, the `-out` directory must not exist yet or be empty;
delete it to retry. The trace run follows the steps of mnt-collector:

1. Runs the program with `LD_PRELOAD` set to the tracer and
   `TRACES_FOLDER=<out>`.
2. Moves the files out of `<out>/traces/`.
3. Finds the raw kernel list (`kernelslist*`), decompresses every
   `kernel-*.trace.xz` it lists, and writes `kernelslist_processed` without the
   `.xz` suffixes.
4. Runs the post-processor on `kernelslist_processed`, which writes
   `kernelslist.g` and one `.traceg` per kernel.
5. Removes the raw traces and `kernelslist_processed` (pass `-keep-raw` to keep
   them).

The result is a directory like:

```
nvidia/traces/atax-256/
├── kernelslist.g                    # memory copies and kernel launches, in order
├── kernel-1-ctx_0x....traceg
├── kernel-2-ctx_0x....traceg
├── kernelslist_ctx_0x...            # the tracer's own list (kept for reference)
├── stats_ctx_0x...                  # the tracer's per-kernel statistics
├── profile.txt                      # the "# Profile Info" report
└── profile_ncu.csv                  # ncu's raw output
```

Flags can replace the environment variables: `-tracer <tracer_tool.so>`,
`-processor <post-traces-processing>`, and `-ncu <ncu>`. Pick the GPU with
`CUDA_VISIBLE_DEVICES`. Traces grow with the number of dynamic instructions,
so start with small inputs. Traces are portable: you can copy the directory to
another machine to simulate it.

### 5. Simulate the trace

```bash
./nvidia/nvidia -trace-dir nvidia/traces/atax-256
./nvidia/nvidia -trace-dir nvidia/traces/atax-256 -device A100
```

The output ends with the simulated time:

```
device:          H100 @ 1755 MHz
kernels:         2
warps:           16
instructions:    ...
simulated time:  ... us
simulated cycles: ...
```

Flags:

| Flag | Default | Meaning |
| --- | --- | --- |
| `-trace-dir` | (required) | Directory that contains `kernelslist.g`. |
| `-device` | `H100` | `H100` or `A100`. |
| `-progress` | off | Print the progress (simulated time, finished kernels, running warps, issued instructions, memory requests in flight) to stderr at this interval, e.g. `-progress 5s`. |
| `-trace-vis` | `false` | Record a Daisen visualization trace into an SQLite database. This makes the simulation much slower. |
| `-output` | `akita_sim_<id>` | Name of that database (only with `-trace-vis`). |
| `-kernel-times FILE` | off | Write per-launch start, end and duration in cycles as JSON. |
| `-opcode-mix FILE` | off | Write dynamic warp instruction counts and pipeline mappings as JSON. |

For opcodes without an exact match, the simulator tries the instruction family,
then a similar opcode, then a one-cycle default. Inspect `-opcode-mix` when
timing depends heavily on a particular instruction.

## Development

```bash
go test ./nvidia/...
golangci-lint run ./nvidia/...
```

The tests use a two-thread-block excerpt of a vectorAdd trace in
`nvidia/trace/testdata/vectoradd`, so they need no GPU.

## Topology configuration and checkpoints

GPU, SM, SMSP, and driver destinations are immutable Spec fields. Builders
supply peer names and addresses before component construction; the hierarchy
uses its deterministic component/port names for forward references, preserving
construction order. `RegisterGPU` only connects ports and checks that the GPU
matches the driver's configured peer and return address. It does not change
routing configuration. Child component lists on builder-returned wrappers are
for assembly and observation; the ticking middleware routes exclusively from
Spec.

Custom platforms pass `driver.Builder.WithDevices`,
`gpu.Builder.WithDriverRemotePort`, `sm.SMBuilder.WithGPURemotePort`, and
`smsp.MakeBuilder().WithSMRemotePort(...).WithVectorMemRemote(...)` during setup.
The previous `Set*RemotePort`/`SetVectorMemRemote` methods and redundant controller
`ID` fields are removed; use `Name()` for component identity. SMSP builders now
have value semantics like the other builders.

A checkpoint must restore exactly with the same executable on the same platform.
Across executables or configuration changes, restoration is best effort: a
loadable checkpoint is used; otherwise loading reports an error. Checkpoints
have no version or configuration-hash gates.

Scheduler lookups binary-search the canonical State slices: IDs increase on
insertion and retirement preserves order. No derived map or pointer cache is
retained across checkpoint restoration.

Traces now have one checkpointed owner, `trace.Store`. `platform.Build` creates
and injects it throughout the hierarchy. Custom platforms create one store with
`trace.NewStore(simulation, name)` and pass it to every participating builder
through `WithTraceStore`; components require it during initialization. Submitted
kernels are copied once to isolate caller mutation. Messages, block queues,
resident warps and in-flight instructions carry launch/block/warp/instruction
identities rather than duplicate traces. The driver releases each launch after
its GPU completion acknowledgment, so completed trace history does not grow.
Registry access supports parallel engines; borrowed immutable values must not
be retained across a restore. Checkpoints include all active trace data and can
restore without the original trace files. Loading checkpoints from before this
trace-ownership migration is best effort.

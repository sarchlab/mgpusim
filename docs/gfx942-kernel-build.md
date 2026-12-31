# Building gfx942 kernels with ROCm 10.2.0

Use AMD ROCm 10.2.0 for checked-in gfx942 kernel binaries.
The native benchmark Makefiles share `amd/benchmarks/gfx942.mk`, and the
seven tensor kernels use the same builder through `Makefile.hip`. The validated AMD Clang 24.0.0git
revision is `bdc35841c97ff51400273b91d7bc05c96e19c2d9`, also used for the MI300X
reference collection.

Install the [ROCm 10.2.0 gfx942 distribution](https://rocm.docs.amd.com/en/docs-10.2.0/install/rocm.html)
on Linux or extract the official `therock-dist-linux-gfx94X-dcgpu-10.2.0.tar.gz`
archive. The compiler needs the usual Linux C++ development headers. To rebuild
one native object and update the copy embedded by its Go sample:

```bash
make -C amd/benchmarks/parboil/sgemm/native ROCM_PATH=/opt/rocm/core-10.2 update-embedded
```

Use `all` (the default) when building only the native object, and `regen-disasm`
to inspect a native object. To force a rebuild, pass `-B` to make.

The `code_fetch_latency` object holds a kernel with a 65536-instruction
straight-line loop body. This compiler crashes in a loop pass on it under the
default 8 MiB stack, so run `ulimit -s unlimited` in the shell before building
that object or rebuilding every kernel.

The `amd/benchmarks/microbench/loopkernels` objects (`instruction_cost`,
`loop_wait` and `instruction_sequence`) have no native directory.
They use hand-written gfx942 assembly from [GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks), assembled
there with ROCm 10.2.0 and embedded unchanged, so that the simulator runs the
bytes the MI300X measured. Rebuild them in GPU Benchmarks.
For `sequence.hsaco`, see the [pinned source, build command and digest](../amd/samples/instruction_sequence/README.md#rebuild-the-recorded-mi300x-object).

The [dispatch variants sample](../amd/samples/dispatch_variants/README.md#rebuild-the-measured-gfx942-object)
also embeds the measured assembly object from GPU Benchmarks. Its rebuild
instructions include the source commit, ISA check and SHA-256 digest.

The `strided_write` sample embeds separate temporal and non-temporal objects
assembled from [GPU Benchmarks' gfx942 store kernel](https://github.com/sarchlab/gpu_benchmarks/blob/c239a34d12a26405374cc21e8c8120173d2d91ef/tier1/strided_store/hip/strided_store.S).
Rebuild both with `make -C amd/benchmarks/microbench/stridedstore/native update-embedded`.

On macOS, run the Linux toolchain in a container. With the distribution extracted
to a local directory containing `.info/version` and `lib/llvm/bin/clang++`:

```bash
ROCM_DIST=/path/to/extracted/rocm-10.2.0
HOST_IMAGE=rocm/dev-ubuntu-24.04@sha256:bdc8e61026cbb844ede93d44d2c50055f51ebb2041906b60182bf3bee3139054
docker run --rm --platform linux/amd64 \
  -v "$PWD:/work" -v "$ROCM_DIST:/rocm:ro" -w /work \
  -e ROCM_PATH=/rocm -e LD_LIBRARY_PATH=/rocm/lib:/rocm/lib/llvm/lib \
  "$HOST_IMAGE" \
  make -C amd/benchmarks/parboil/sgemm/native update-embedded
```

The pinned ROCm 7.2.4 container provides Linux C++ development headers. The recipe invokes the
compiler and bundler from the mounted 10.2.0 distribution by absolute path.
The compiler produces a device-only bundle. The shared builder unbundles the
linked `gfx942` ELF and validates its target before replacing the output file.


## Rebuild every checked-in gfx942 kernel

Run from the repository root in the Linux build environment above. Export
`ROCM_PATH` if ROCm 10.2.0 is installed outside `/opt/rocm`.

```bash
(
set -euo pipefail
find amd/benchmarks -name Makefile -type f -exec grep -lE '^include .*gfx942[.]mk$' {} + |
while IFS= read -r recipe; do
  make -B -C "$(dirname "$recipe")" update-embedded
done
make -B -C amd/benchmarks/dnn/gputensor/native -f Makefile.hip update-embedded
make -B -C amd/benchmarks/microbench/stridedstore/native update-embedded
)
```

These commands rebuild the device translation units and refresh their checked-in
embedded objects. VectorAdd's embedded gfx942 object is named `kernels.hsaco`.
N-Body uses `nbody_gfx942.hsaco`. To refresh the checked-in LLVM references after
the kernel rebuild, run this in the same environment:

```bash
(
set -euo pipefail
find amd/benchmarks -name Makefile -type f -exec grep -lE '^include .*gfx942[.]mk$' {} + |
while IFS= read -r recipe; do
  directory=$(dirname "$recipe")
  reference=$(sed -n 's/^DISASM = //p' "$recipe")
  if [ -n "$reference" ] && [ -f "$directory/$reference" ]; then
    make -C "$directory" regen-disasm
  fi
done
)
```

For these bulk commands on macOS, use the same container mounts and environment
as above and run the commands in a Bash shell from `/work`.

The MI300X parity ports use the GPU Benchmarks v1.1 device implementations and
its ROCm optimization settings. In particular, FFT, Needleman–Wunsch, CutCP,
LBM and Binomial Options use `-O3` without simulator-only fast-math flags.
The gfx803 device binaries and their build recipes retain their existing
toolchains.

The `global_memory_concurrency` sample also embeds its four upstream code
objects unchanged. Build them from the [GPU Benchmarks source](https://github.com/sarchlab/gpu_benchmarks/tree/74129312e96796e6ccd79e6f041fc2440f7e126e/tier1/global_memory_concurrency/hip)
with ROCm 10.2.0 and copy
`global_memory_{read,write,control_read,control_write}.hsaco` into
`amd/benchmarks/microbench/globalmemoryconcurrency/`. Both hosts launch
one 256-thread work-group per offered group and verify results after the
timed dispatch. For example:

```sh
go run ./amd/samples/global_memory_concurrency -arch cdna3 -gpu mi300x \
  -timing -verify -payload-bytes 1500160 -grid cfd5 -operation write
```

### CU issue and concurrency probes

The `cu_loop`, `cu_grid`, and `cu_vmem` samples embed the gfx942 ELF objects
from [GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/8884299e5e1178cafe3013f4aece66c72e5086f6/common_hip/cu_issue).
Build each native target with ROCm 10.2.0 and copy the corresponding
`tier1/<sample>/hip/<sample>.hsaco` to `amd/benchmarks/microbench/cuissue/`.
The same ELF supplies every symbol for that family. The calibration uses one
dispatch per invocation with the native vector-add warmup disabled.

```sh
go run ./amd/samples/cu_loop -arch cdna3 -gpu mi300x -verify -program address_serial_k4 -waves-per-group 4 -rounds 16
go run ./amd/samples/cu_grid -arch cdna3 -gpu mi300x -verify -program control_read -workgroups 32
go run ./amd/samples/cu_vmem -arch cdna3 -gpu mi300x -verify -operation write -pattern rotate -shape k4_g8 -rounds 8
```

### Wide and sustained vector memory

The simulator embeds 22 single-symbol gfx942 objects from [GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/a1689589dc85e0a68adc84ab50aad5186766cc87) for the
`wide_memory` and `sustained_memory` samples. In the matching GPU Benchmarks
checkout, run the two native Makefiles with ROCm 10.2.0 and copy their objects
to this checkout.

```sh
make -C "$GPU_BENCHMARKS/tier1/wide_memory/hip" PLATFORM=rocm
make -C "$GPU_BENCHMARKS/tier1/sustained_memory/hip" PLATFORM=rocm
cp "$GPU_BENCHMARKS"/tier1/{wide_memory,sustained_memory}/hip/*.hsaco amd/benchmarks/microbench/widememory/
```

### Cross-XCD line handoff

The producer, read consumer, and in-place read/write consumer share one code object from
[GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/45ebaa0ba2392703559961e993eb8e74a5ee1686/tier1/xcd_line_handoff/hip).
The MI300X run used a preassembled timed object. ROCm 10.2.0 hipcc linked
the host executable with that object embedded. Reproduce the measured file
with upstream Clang and LLD 20.1.8 from the pinned source checkout:

```sh
cd "$GPU_BENCHMARKS/tier1/xcd_line_handoff/hip"
make -B PLATFORM=rocm AMDGPU_CC=/path/to/llvm-20.1.8/bin/clang \
  AMDGPU_LD=/path/to/llvm-20.1.8/bin/ld.lld xcd_line_handoff.hsaco
echo 'a51546d177ba573b952c443de80571e3f3499b641c48df30094d4677b69d336f  xcd_line_handoff.hsaco' | sha256sum -c -
cp xcd_line_handoff.hsaco measured.hsaco
```

The simulator embeds the ROCm 10.2.0 build. Rebuild it using AMD Clang and AMD LLD, revision
`bdc35841c97ff51400273b91d7bc05c96e19c2d9`:

```sh
make -B PLATFORM=rocm ROCM_PATH=/opt/rocm/core-10.2 xcd_line_handoff.hsaco
echo '962ca26e1b9621c825c65252994e65a0444cb693076188b2c5188ee61f25f584  xcd_line_handoff.hsaco' | sha256sum -c -
```

The linker writes its version in the non-loadable ELF `.comment` section.
Removing that section from both objects produces byte-identical files,
including the executable instructions, kernel descriptors and metadata.
Verify with LLVM 20.1.8:

```sh
for f in measured.hsaco xcd_line_handoff.hsaco; do
  /path/to/llvm-20.1.8/bin/llvm-objcopy --remove-section=.comment "$f" "$f.normalized"
done
cmp measured.hsaco.normalized xcd_line_handoff.hsaco.normalized
echo '38bc6f9dffe22196199ade669f50ea0c295def4148fdfc8618131ec369ae89fb  measured.hsaco.normalized' | sha256sum -c -
```

### Rotated XCD block handoff

The block pattern embeds the timed object built for MI300X, including two
producer symbols and three consumer symbols. The legacy line object stays
unchanged. Use the [GPU Benchmarks source](https://github.com/sarchlab/gpu_benchmarks/tree/a9df3fcfa49363a01d1e0a0e1c4271f4847f0bf1/tier1/xcd_line_handoff/hip)
with AMD Clang and AMD LLD 24.0.0 at revision
`bdc35841c97ff51400273b91d7bc05c96e19c2d9`.

```sh
cd "$GPU_BENCHMARKS/tier1/xcd_line_handoff/hip"
make -B PLATFORM=rocm ROCM_PATH=/opt/rocm/core-10.2 all check-isa
echo '3014efe39a23be3c6c32849f2ca1468c881524d23f7c957b9c0dbec9d39da573  xcd_block_handoff.hsaco' | sha256sum -c -
```

Only `xcd_block_handoff.hsaco` belongs in the simulator. The diagnostic
object reads hardware XCD IDs and is never timed. Run a small verified
case from the simulator repository with

```sh
go run ./amd/samples/xcd_line_handoff -arch=cdna3 -gpu=mi300x -timing -verify \
  -pattern=block_handoff -payload-kib=2048 -bytes-per-wave=8192 -rotation=8 \
  -producer-op=read_write -consumer-op=read_write -consumer-buffer=same
```

### H2D overwrite

Both probes execute `global_memory_read`. The setup kernel `h2d_prepare`
uses the seeded-write variant of the same assembly source. Check out
[GPU Benchmarks d1c70f2d](https://github.com/sarchlab/gpu_benchmarks/tree/d1c70f2d6397a43b8ca001c9545e3729767b42aa/tier1/h2d_overwrite/hip)
in a separate directory. From the MGPUSim root, rebuild the two ELF objects
using ROCm 10.2.0 (AMD Clang/LLD revision
`bdc35841c97ff51400273b91d7bc05c96e19c2d9`):

```sh
git -C "$GPU_BENCHMARKS" rev-parse HEAD # d1c70f2d6397a43b8ca001c9545e3729767b42aa
objects="$GPU_BENCHMARKS/tier1/h2d_overwrite/hip"
make -B -C "$objects" PLATFORM=rocm ROCM_PATH=/opt/rocm/core-10.2 \
  h2d_prepare.hsaco global_memory_read.hsaco
(cd "$objects" && sha256sum -c - <<'HASHES'
aaaeb4ec682e8d880234a175beb6adecb2c753c6d3408f6d79108a2e3e353546  h2d_prepare.hsaco
75ddb2664eba081f0ac3c67a00bf942ecb85f7c6e5a789b22f72da71d2c695d9  global_memory_read.hsaco
HASHES
)
for file in h2d_prepare.hsaco global_memory_read.hsaco; do
  cmp "$objects/$file" "amd/benchmarks/microbench/globalmemoryconcurrency/$file"
done
```

The recorded MI300X executable has SHA-256
`11d26d57065685b432a96a80c752318acda615cace22eec32c4fe10aedce5c95`.
The bytes between each ELF symbol pair `_binary_<name>_hsaco_start` and
`_binary_<name>_hsaco_end` in that executable match the corresponding
checked-in object byte for byte, including the previously embedded read.
The [measurement manifest](../gpu_perf_scripts/calibration/release/mi300x-h2d-overwrite-measured-elf.json)
records the source executable digest, individual sizes and digests.

### Sequential memory scan

The read and write kernels both come from [GPU Benchmarks' sequential scan
assembly](https://github.com/sarchlab/gpu_benchmarks/tree/5ddca249f8f87a8abeb4d623c8e8f69eec2d4f4d/tier1/sequential_memory_scan/hip).
From that source directory, use the standard compiler to regenerate both ELFs.

```sh
make -B PLATFORM=rocm ROCM_PATH=/opt/rocm/core-10.2 sequential_scan_read.hsaco sequential_scan_write.hsaco
```

MGPUSim loads the two objects in `amd/benchmarks/microbench/sequentialscan`.
The [overwrite controls](https://github.com/sarchlab/gpu_benchmarks/tree/c426ca2ca97e0dd408bdce49ddc7a8d69ce781a3/tier1/sequential_memory_scan/hip)
use these byte-identical objects on hardware. The original three conditions
were measured with a ROCm 7.2.4 build. The
instruction bytes and all parsed dispatch descriptors match the ROCm 10.2
objects. The 88 read-instruction bytes have SHA-256
`e3a7759a202daec1ec68169106ec6d728f3cd6149c18b0b8c2b4c89dd5b8d547`,
and the 64 write-instruction bytes have SHA-256
`549c13142aa085d938f08ec17d916bf0816053eeee8e10a61c73de5d217548c4`.

### Instruction startup and code-region chase

Use a separate checkout of [GPU Benchmarks at 13614de](https://github.com/sarchlab/gpu_benchmarks/tree/13614de293eb4c044995b8d6af3ccefd38d8f68f).
From the MGPUSim root, rebuild both linked images with ROCm 10.2.0 and
compare them with the embedded copies used to pair against the MI300X traces.

```sh
git -C "$GPU_BENCHMARKS" rev-parse HEAD # 13614de293eb4c044995b8d6af3ccefd38d8f68f
for sample in instruction_startup instruction_page_chase; do
  make -B -C "$GPU_BENCHMARKS/tier1/$sample/hip" PLATFORM=rocm \
    ROCM_PATH=/opt/rocm/core-10.2 "$sample.hsaco" check-isa
done

cmp "$GPU_BENCHMARKS/tier1/instruction_startup/hip/instruction_startup.hsaco" \
  amd/benchmarks/microbench/instructionstartup/instruction_startup.hsaco
cmp "$GPU_BENCHMARKS/tier1/instruction_page_chase/hip/instruction_page_chase.hsaco" \
  amd/benchmarks/microbench/instructionpointerchase/instruction_page_chase.hsaco
sha256sum -c - <<'HASHES'
9d4e9e82d328d9b85458a00cc68bea9aa11e7275970820ad1cb6eabc93fe93cf  amd/benchmarks/microbench/instructionstartup/instruction_startup.hsaco
caee234638429b66efaa7608e4b6fb089fadcaaaef762b577b6e9c2ebea1433f  amd/benchmarks/microbench/instructionpointerchase/instruction_page_chase.hsaco
HASHES
```

### Memory-level bandwidth

The `memory_level_bandwidth` sample embeds the eight hand-written gfx942
objects of [GPU Benchmarks' memory-level bandwidth
assembly](https://github.com/sarchlab/gpu_benchmarks/tree/a72fca34bf82ac7164be13ab5838f7fb9ffefccf/tier1/memory_level_bandwidth/hip)
(sarchlab/gpu_benchmarks#241) unchanged: one object per operation, burst and
cache policy, assembled by ROCm 10.2.0 from one source. The MI300X reference
was collected at `dbfa40e`, whose `device_scope` objects were named
`bypass_l1`; the `.text` sections of all eight objects are byte-identical.
From the source directory, rebuild, check and copy them:

```sh
make -B PLATFORM=rocm all check-isa
cp memory_level_bandwidth_*.hsaco "$MGPUSIM/amd/benchmarks/microbench/memorylevelbandwidth/"
```

The checked-in objects have these SHA-256 values:

| Object | SHA-256 |
| --- | --- |
| `memory_level_bandwidth_read_k32_default.hsaco` | `2c15825a02f187e16eb735d926b7b96d063a93697262c58e3b82e62a8e52da35` |
| `memory_level_bandwidth_read_k32_device_scope.hsaco` | `aa110be2ef0ed43b3fc261502a174ef12a504e30a80c1a4834c16d139ca299c3` |
| `memory_level_bandwidth_read_k8_default.hsaco` | `a2a8684701670b65ec5af6a151a12f52679657b5071d0f84a04fe61a618a89fb` |
| `memory_level_bandwidth_read_k8_device_scope.hsaco` | `26b3bd0d65a64f2e87aad1ccb8f78700e1fbc48720da5c1b1ca779ffb1cce4fd` |
| `memory_level_bandwidth_write_k32_default.hsaco` | `3fc96492fb0f8ea131c11a9b419b88af44bcc4f8ed8b424b75aa128d73a60c2c` |
| `memory_level_bandwidth_write_k32_device_scope.hsaco` | `8df5f0a0769bd3c575826bbbc28db057f359384b05044a5a17c884f987b74b6e` |
| `memory_level_bandwidth_write_k8_default.hsaco` | `c093a2076c62ae83cf45c7fa190681573b98b505d3e1ae2dbc0dfd2093da2121` |
| `memory_level_bandwidth_write_k8_device_scope.hsaco` | `787414e5c7316fa534f2f3708dc487a9c3e47f3202eae43b3bead8a98bb1ea5d` |

For example:

```sh
go run ./amd/samples/memory_level_bandwidth -arch cdna3 -gpu mi300x -timing -verify \
  -operation read -cache-policy device_scope -burst 32 -workgroups 64 -working-set-mib 128 -passes 1
```

## L2 set-index probe

The sample embeds the linked GPU Benchmarks assembly object without rebuilding
it in Go. In a checkout of GPU Benchmarks at the reference revision, run

```bash
make -C tier1/l2_index_probe/hip PLATFORM=rocm l2_index_probe.hsaco check-isa
cp tier1/l2_index_probe/hip/l2_index_probe.hsaco "$MGPUSIM/amd/benchmarks/microbench/l2indexprobe/"
```

Set `MGPUSIM` to the simulator checkout. Use the same ROCm installation as
the hardware sweep. Check the SHA-256 of the whole object before comparing
the simulated kernel to the measured dispatches.

The embedded object was built with ROCm 10.2.0 at GPU Benchmarks commit
[`424bb319fe79cc37856cf74529cd93ad38131de5`](https://github.com/sarchlab/gpu_benchmarks/tree/424bb319fe79cc37856cf74529cd93ad38131de5/tier1/l2_index_probe/hip)
by [run 48986292464](https://github.com/sarchlab/gpu_benchmarks/actions/runs/48986292464).
Its SHA-256 is `632aa2bb47155b7b8595a61681f169027d7f3b07514c8ca119561d193d3d3871`.

## Store Ack Latency

The MI300X sample embeds the seven original HSACOs used for the
hardware capture with ROCm 10.2.0 and [GPU Benchmarks #272](https://github.com/sarchlab/gpu_benchmarks/pull/272)
at [22fab130](https://github.com/sarchlab/gpu_benchmarks/tree/22fab13001abceffec80d3f2c96acdfe7f0c06c6/tier1/store_ack_latency/hip).
Set `MGPUSIM` to the absolute path of the simulator checkout. Rebuild with
ROCm 10.2.0 in that GPU Benchmarks checkout and check the entire objects
against the measured files before replacing any embedded object.

```sh
make -B -C tier1/store_ack_latency/hip PLATFORM=rocm all check-isa &&
  (cd "$MGPUSIM/amd/benchmarks/microbench/storeacklatency" && sha256sum store_ack_latency_k*.hsaco) |
  (cd tier1/store_ack_latency/hip && sha256sum -c -)
```

The release reference builder checks each embedded source SHA-256 against
the measured source before packing the clocked object. The sample can
also run without instrumentation from the simulator checkout.

```sh
go run ./amd/samples/store_ack_latency -arch=cdna3 -gpu=mi300x -timing -verify \
  -waves=4 -burst=8 -offset-bytes=2048 -kib-per-wave=512 -sweeps=64 -workgroups=1
```

## Instruction Fetch Layout

The [GPU Benchmarks source at 25fecfc8](https://github.com/sarchlab/gpu_benchmarks/tree/25fecfc8e81f45ec1a30c97e94661131246720f3/tier1/instruction_fetch_layout/hip)
contains the assembly, the exact 517-instruction sequence from the FP32
hipBLASLt setup, and the checks for the source and instrumented layouts.
The [AMD MIT notice](../amd/benchmarks/microbench/instructionfetchlayout/LICENSE)
covers the embedded setup. The simulator embeds the same gfx942 code object
as the HIP executable. Its SHA-256 is
`dac0f2a5b7c58539e494583efe1aa5de2d72cdcddf1ab76f3e1fbb1f0bca88ae`.

Set `MGPUSIM` to the simulator checkout. Rebuild in that GPU Benchmarks
checkout with ROCm 10.2.0 and compare the bytes before updating the object.

```sh
make -B -C tier1/instruction_fetch_layout/hip PLATFORM=rocm all check-isa &&
  cmp tier1/instruction_fetch_layout/hip/instruction_fetch_layout.hsaco \
      "$MGPUSIM/amd/benchmarks/microbench/instructionfetchlayout/instruction_fetch_layout.hsaco"
```

Run the original object without the measurement probes from MGPUSim.

```sh
go run ./amd/samples/instruction_fetch_layout -arch=cdna3 -gpu=mi300x -timing -verify \
  -shift-bytes=512 -workgroups=16 -waves-per-group=4 -launch-count=2
```

[Release calibration](../gpu_perf_scripts/calibration/release/README.md#instruction-fetch-layout)
replays the instrumented image for the selected symbol. The benchmark uses
the same 26 setup words and mapped host error flags as HIP. Only an incorrect
result writes a flag. Each wave in each launch has its own word.

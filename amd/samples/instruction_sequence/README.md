# Instruction sequence

Run one controlled pair of instructions on CDNA3. The default mode is functional.
For example, to check the result for a short 16-wave case from the repository root:

```sh
go run ./amd/samples/instruction_sequence -arch cdna3 -gpu mi300x -verify \
  -instruction-pair valu_lds -dependency dependent -instruction-gap 4 \
  -num-waves 16 -iterations 32
```

For a timing comparison, use the release runner. Fit kernel duration against
iterations at 1024, 4096 and 16384. For a given pair, gap and wave count,
compare the dependent and independent slopes in ns/iteration. They contain
the loop, checksum, filler and, on memory paths, wait instructions. A slope
difference measures the exposed cost of changing register readiness in this
schedule. It does not by itself establish instruction latency.

- `-pattern dependency_chain` selects the new kernels. `-instruction-pair`
  accepts valu_valu, valu_salu, valu_branch, salu_valu, salu_branch,
  valu_vmem, valu_lds and firstlane. Use `-dependency dependent` or
  `-dependency independent`, `-instruction-gap` 0, 1, 2, 3, 4, 8, 16 or
  64 and `-num-waves` 1, 4 or 16. All launches use one full workgroup.
- The VCC and EXEC branches have implicit operands. Their independent
  producer writes scratch SGPRs while the original full mask remains live.
  This also changes the special-register write, and EXEC is used implicitly
  by vector instructions. Either branch taking its target skips one
  checksum update and fails verification.
- `-pattern loop_control` and `-pattern loop_layout` run the existing
  loop_wait kernels through the same benchmark implementation as the
  standalone sample. For entry offsets use `-pattern loop_layout
  -layout entry_offset_64`. Legacy patterns use `-threads-per-block` and
  reject the dependency-specific flags `-num-waves`, `-instruction-pair`,
  `-dependency` and `-instruction-gap`. The original calibration series cover both
  legacy families once. instruction_cost remains independent.

## Rebuild the recorded MI300X object

The embedded `sequence.hsaco` is the binary used for the 1,152 MI300X
configurations in `mi300x-instruction-sequence.json.gz`. It was built with
[ROCm 10.2.0](../../../docs/gfx942-kernel-build.md) from
[GPU Benchmarks fe26857](https://github.com/sarchlab/gpu_benchmarks/tree/fe26857b80dbdcf64c80808c84213252a0e54dbe/tier1/instruction_sequence/hip).
The collection recorded rocprofv3 1.4.2 and ROCm 10.2.0. The ELF comment
identifies AMD LLD 24.0.0, revision
`bdc35841c97ff51400273b91d7bc05c96e19c2d9`.

In a GPU Benchmarks checkout at that revision, run the following with the
ROCm 10.2.0 installation on your PATH. Adjust the installation path if needed.

```sh
export ROCM_PATH=/opt/rocm/core-10.2
export PATH="$ROCM_PATH/bin:$PATH"
make -B -C tier1/instruction_sequence/hip PLATFORM=rocm ROCM_PATH="$ROCM_PATH" all check-isa
sha256sum tier1/instruction_sequence/hip/sequence.hsaco
```

The archived and embedded SHA-256 is
`93d0ad75891577fbaf3f11640d95e3e0712f19a7d342d622ea567786325fd103`.
When updating the [calibration reference](../../../gpu_perf_scripts/calibration/release/README.md#instruction-sequence),
copy the binary used for collection into `amd/benchmarks/microbench/loopkernels`
and check its digest against the reference before rebuilding the sample.

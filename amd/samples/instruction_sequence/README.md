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
  -layout entry_offset_64`. The original calibration series cover both
  legacy families once. instruction_cost remains independent.

Build the gfx942 object in the paired GPU Benchmarks checkout with
`make -C tier1/instruction_sequence/hip PLATFORM=rocm all check-isa`.
Copy the resulting sequence.hsaco into amd/benchmarks/microbench/loopkernels.
Use the native measurement revision and verify the object matches before
rebuilding the reference.

The initial object was assembled from GPU Benchmarks commit
fe26857b80dbdcf64c80808c84213252a0e54dbe with Clang 22.1.3
(`-x assembler-with-cpp --target=amdgcn-amd-amdhsa -mcpu=gfx942 -nogpulib -c`)
and linked with LLD 19.1.7 (`ld.lld -shared`). Its SHA-256 is
`c4c79ada104c9e4b2095e0aff7e020fce8a7c2e6193136751379f25cd75e4fd2`.

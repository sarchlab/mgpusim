# Instruction pointer chase

The gfx942 sample traverses a chain of 64-byte-spaced instruction blocks on
one wave. The sequential and shuffled orders visit the same relative code
addresses with the same opcode sequence. Every node encodes the next target
offset in an instruction literal. The measured dispatch also includes
kernarg setup, the pass loop, and writing the visit count.

The embedded `instruction_pointer_chase.hsaco` is the identical ROCm 10.2.0
device object used by the GPU Benchmarks collector. Rebuild it in GPU
Benchmarks with `make PLATFORM=rocm instruction_pointer_chase.hsaco` in
`tier1/instruction_pointer_chase/hip`, then copy that exact file here. The
reference builder records its SHA-256.

Run one verified timing case from the simulator repository:

```sh
go run ./amd/samples/instruction_pointer_chase \
  -arch cdna3 -gpu mi300x -timing -verify -report-kernel-dispatches \
  -target-blocks 1024 -target-order shuffled -passes 4
```

The sample records the target kernel duration. At fixed footprint and
order, fit durations at one, two, four, and eight passes against the
number of targets visited. The resulting slope is time per dependent hop,
including its scalar instructions and jump as well as exposed fetch time.

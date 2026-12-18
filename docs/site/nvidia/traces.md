---
title: Trace files
description: Read kernelslist.g, decode a warp instruction, and check whether a trace covers a full launch.
---

**What will the simulator replay?** Open [`kernelslist.g`](https://github.com/sarchlab/mgpusim/blob/main/nvidia/trace/testdata/vectoradd/kernelslist.g) in the bundled Vector Add example.

```text
MemcpyHtoD,0x00007fb0fc400000,200000
MemcpyHtoD,0x00007fb0fc430e00,200000
kernel-1.traceg
```

The first two rows describe host-to-device copies. The [benchmark loader](https://github.com/sarchlab/mgpusim/blob/main/nvidia/benchmark/benchmark.go) reads them but skips the transfers during replay. Each kernel row names a plain-text `.traceg` file. Keep the list and every file it names together. The [reader](https://github.com/sarchlab/mgpusim/blob/main/nvidia/trace/reader.go) supports Accel-Sim trace versions 5 and 6.

## Count the recorded blocks

The [kernel header](https://github.com/sarchlab/mgpusim/blob/main/nvidia/trace/testdata/vectoradd/kernel-1.traceg) describes the original 196-block grid. Only two blocks appear in the file. Check the body from the repository root.

```sh
grep '^thread block =' nvidia/trace/testdata/vectoradd/kernel-1.traceg
```

Replay uses those two blocks. Each contains eight warps with 17 instructions apiece, giving 16 warps and 272 dynamic warp instructions. The reported time covers this excerpt. Multiplying by 98 would ignore how the GPU runs blocks in parallel.

## Decode a global load

In block 0, warp 0, look for the instruction at program counter `00a0`.

```text
00a0 ffffffff 1 R4 LDG.E 1 R4 4 1 0x7fb0fc430e00 4 0
```

| Fields | Meaning |
| --- | --- |
| `00a0 ffffffff` | Program counter in hex and a mask with all 32 lanes active |
| `1 R4 LDG.E 1 R4` | A global load with one destination and one source, both named R4 |
| `4 1 0x7fb0fc430e00 4 0` | Four bytes per lane, base-plus-stride encoding, base address, four-byte stride, and a zero immediate |

The [memory model](../memory/) groups these addresses into a single cache line. The [warp scheduler](../smsp/) uses the register names to determine when the next instruction that reads R4 can issue.

For a new trace encoding, start with `extractInst` in the reader and the [instruction fields](https://github.com/sarchlab/mgpusim/blob/main/nvidia/trace/trace.go). The [test traces](https://github.com/sarchlab/mgpusim/tree/main/nvidia/trace/testdata) include both format versions.

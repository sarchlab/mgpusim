# NVIDIA simulator

Replay a recorded CUDA workload on the H100 or A100 timing model.
From the repository root, try the bundled Vector Add trace.

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd
```

[Collect traces](../docs/nvidia.md#workflow) · [Simulation flags](../docs/nvidia.md#5-simulate-the-trace) · [Timing accuracy](../docs/nvidia.md#timing-accuracy)

## Topology configuration and checkpoints

See the [NVIDIA development guide](../docs/nvidia.md#topology-configuration-and-checkpoints)
for custom platforms and checkpoint ownership.

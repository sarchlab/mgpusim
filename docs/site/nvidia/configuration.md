---
title: Device configuration
description: Compare NVIDIA presets and isolate the effect of the modeled driver delay with a short Go experiment.
---

**Which settings change when you choose a device?** The [platform presets](https://github.com/sarchlab/mgpusim/blob/main/nvidia/platform/platform.go) configure one GPU, its driver, and a shared trace store. The command defaults to H100. Both presets use four SM sub-partitions per streaming multiprocessor (SM).

| Preset | Core clock | SMs | L2 size |
| --- | ---: | ---: | ---: |
| H100 PCIe | 1,755 MHz | 114 | 50 MiB |
| A100 | 1,410 MHz | 108 | 40 MiB |

See [Inside an NVIDIA GPU](../gpu/) to compare the two layouts. The A100 configuration inherits the remaining H100 settings and has no separate hardware calibration. See [Choose a GPU](../../getting-started/choosing/) and [NVIDIA validation](../../getting-started/accuracy/#nvidia-h100-pcie) for the scope of each model.

## How much time goes to launching the kernel?

After the [first replay](../../getting-started/nvidia/), compare two runs with the same trace and H100 configuration. Set the second run's driver delay to zero. Save this example as `launch.go` at the repository root and run `go run launch.go`.

```go
package main

import (
    "fmt"
    "log"

    "github.com/sarchlab/mgpusim/v5/nvidia/platform"
    "github.com/sarchlab/mgpusim/v5/nvidia/runner"
)

func main() {
    baseline := platform.H100()
    variant := baseline
    variant.LaunchOverheadLatency = 0

    for i, device := range []platform.Device{baseline, variant} {
        path := fmt.Sprintf("launch-%d.json", i)
        result, err := runner.Run(runner.Options{
            TraceDir:        "nvidia/trace/testdata/vectoradd",
            Device:          device,
            KernelTimesFile: path,
        })
        if err != nil {
            log.Fatal(err)
        }
        fmt.Printf("%s  %d warps  %d instructions  %d cycles\n",
            path, result.NumWarps, result.NumInsts, result.Cycles())
    }
}
```

Compare `launch-0.json` (baseline) with `launch-1.json` (variant). The [driver](../driver/) should send the second run's kernel earlier. Expect the total to fall by about 2,000 cycles while the kernel's own `cycles` stays close. Check that both runs replay 16 warps and 272 instructions.

## Change one hardware parameter

Replace the line that sets the delay with `variant.GPU.CWDIssueWidth = 1` to study [block dispatch](../dispatch/), or with `variant.GPU.L2BankLatency = 280` for [memory timing](../memory/). Save the first pair of JSON files before rerunning the example. Keep device-specific settings in the platform configuration. The [developer reference](https://github.com/sarchlab/mgpusim/blob/main/docs/nvidia.md#topology-configuration-and-checkpoints) covers custom builders, routing, and checkpoints.

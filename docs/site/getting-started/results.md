---
title: How to interpret results
description: Find the simulated GPU time for FIR and Vector Add and check what each run measured.
---

The GPU time MGPUSim reports is a prediction. The time you waited for the command includes running the simulator on your CPU. Use **simulated time** to compare GPU designs.

## AMD · FIR filter

**`Passed!`** means the filter output matched the CPU reference. To see how long the modeled GPU spent on the kernel, run this query from the directory containing `fir.sqlite3`.

```sh
sqlite3 -readonly -header -column fir.sqlite3 "
  SELECT round(Value * 1e6, 3) AS kernel_us
  FROM mgpusim_metrics
  WHERE What = 'kernel_time'
    AND Location = 'GPU[1].CommandProcessor';"
```

The [MI300X example](../../amd/device-configuration/#change-l2-latency-on-mi355x-only) took **5.007 µs** for the entire launch, covering all 16 workgroups. The database stores seconds, so the query multiplies by one million.

If you [browse the database](../../experiments/results/#browse-the-database), you’ll also see a `Driver` time. It includes the same launch from the driver’s perspective. Adding the two would count the kernel twice.

## NVIDIA · Vector Add

Look for **1 kernel, 16 warps and 272 warp instructions**. The [bundled trace](../../nvidia/traces/) contains two blocks of eight warps. Each warp executes 17 instructions, giving 16 × 17 = 272. The timing covers those two blocks.

The terminal reports total simulated time, including the driver’s launch delay. To isolate the kernel, open [`times.json`](../nvidia/#inspect-one-launch) and read `cycles`. Divide by 1,755 to get microseconds at the H100 preset’s 1,755 MHz clock.

## Try a comparison

- **AMD** · [Double the input](../../experiments/results/#double-the-input) and check whether twice as many workgroups take twice as long.
- **NVIDIA** · [Remove the launch delay](../../nvidia/configuration/) and compare total cycles with kernel cycles.

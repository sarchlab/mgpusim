---
title: LLM inference
description: Run prefill and one decode step on MI300X or replay a miniature Transformers prefill trace on H100.
---

**Prefill** processes the prompt and fills the key-value (KV) cache. **Decode** uses the preceding token and extends that cache one step at a time. Report the two stages separately. Doubling the prompt length and doubling the number of generated tokens change different parts of the workload.

## Generate two tokens on MI300X

The [AMD Tier 5 samples](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier5) use native HIP kernels for TinyStories and SmolLM2. Start with TinyStories case 0.

1. Export `TIER5_BUNDLE` as the absolute path to an empty directory. Follow the [bundle instructions](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier5#calibration-inputs) to verify and extract the v2 gfx942 archive there. It contains launch plans, GPU binaries and reference outputs.
2. [Prepare the weights and prompt](https://github.com/sarchlab/mgpusim/tree/main/amd/benchmarks/tier5#local-execution) for `--ids 0` using the specified GPU Benchmarks revision. The archive omits the weights.
3. Run a short functional check from the MGPUSim root with `TIER5_BUNDLE` exported.

```sh
go run ./amd/samples/tinystories_inference -gpu=mi300x \
  -model-size=260000 -precision=fp16 -batch=1 -context=16 \
  -tokens=2 -verify -disable-rtm
```

Look for `Generated tokens (step-major)`. Prefill produces the first token and one decode step produces the second. For timing, add `-timing -report-kernel-dispatches`. Remove `-tokens=2` to run all eight steps of case 0.

| Model | Sizes | Prompt lengths in tokens |
| --- | --- | --- |
| TinyStories | 260K, 15M | 16, 64, 256 |
| TinyStories | 42M, 110M | 16, 64, 256, 1024 |
| SmolLM2 | 135M, 360M | 16, 64, 256, 1024 |

Each group supports batches of 1, 4, 16 or 64 and FP16, BF16 or mixed FP8. Prepare the inputs for each new case before running it.

## Study prefill on H100

The [NVIDIA Tier 5 selection](https://github.com/sarchlab/gpu_benchmarks/pull/261) includes miniature Llama, Ministral, Qwen, GLM, gpt-oss and DeepSeek models. They use Hugging Face Transformers with random weights. For example, [Llama 3.1](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier5/llama_inference) processes one prompt and returns logits for its last position.

[Record a trace](../../nvidia/collection/) for each prompt length. Check the [H100 modeling limits](../../validation/nvidia/) before interpreting the timings. These traces measure prefill only. They cannot estimate sustained decode throughput or the cost of running a full-size model.

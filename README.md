# MGPUSim

[![MGPUSim Test](https://github.com/sarchlab/mgpusim/actions/workflows/mgpusim_test.yml/badge.svg)](https://github.com/sarchlab/mgpusim/actions/workflows/mgpusim_test.yml)
[![Documentation](https://img.shields.io/badge/docs-guides-00748a)](#documentation)
[![Calibration Report](https://img.shields.io/badge/calibration-report-00748a)](https://sarchlab-calibration-report.netlify.app/?project=mgpusim)
[![Go Reference](https://pkg.go.dev/badge/github.com/sarchlab/mgpusim/v5.svg)](https://pkg.go.dev/github.com/sarchlab/mgpusim/v5)

MGPUSim is a GPU simulator for computer architecture research, written in Go
on the [Akita](https://github.com/sarchlab/akita) framework.

- **AMD · Execution-driven.** A Go host launches GPU kernel binaries compiled from HIP programs.
- **NVIDIA · Trace-driven.** MGPUSim replays SASS instruction traces collected from CUDA programs with the Accel-Sim NVBit tracer.

Both paths support Triton kernels and LLM inference workloads. The AMD
samples cover both prompt prefill and token-by-token decoding.

## What can you do with MGPUSim?

- **Explore GPU designs.** Change a scheduler, cache or TLB and measure its effect on kernel time.
- **Study multi-GPU systems.** Compare thread placement and memory management policies. Measure the cost of remote access and page migration.
- **Run real workloads.** Study how GPU libraries, fused Triton kernels and language models use the hardware.
- **Diagnose bottlenecks.** Check long runs early with [AkitaRTM](https://github.com/sarchlab/akita/tree/main/monitoring) and follow individual requests in [Daisen](https://github.com/sarchlab/akita/tree/main/daisen).

## Quick start

Install [Go 1.27 or newer](https://go.dev/dl/). Both examples run without a physical GPU.

```sh
git clone https://github.com/sarchlab/mgpusim.git
cd mgpusim
```

### AMD · Execute a kernel binary

```sh
go run ./amd/samples/fir -timing -verify -metric-file-name=fir
```

The MI300X model runs a finite impulse response filter. `Passed!` means the output
matches the CPU reference. Omit `-timing` for functional emulation.
Open `fir.sqlite3` in [SQLite Viewer for VS Code](https://marketplace.visualstudio.com/items?itemName=qwtel.sqlite-viewer)
or [DB Browser for SQLite](https://sqlitebrowser.org/dl/), or query kernel time directly.

```sh
sqlite3 -readonly -header -column fir.sqlite3 "
  SELECT Location, round(Value * 1e6, 3) AS time_us
  FROM mgpusim_metrics WHERE What = 'kernel_time';"
```

### NVIDIA · Replay a SASS trace

```sh
go run ./nvidia -trace-dir nvidia/trace/testdata/vectoradd
```

The [bundled Vector Add trace](nvidia/trace/testdata/vectoradd/) contains two thread blocks.
The H100 model reports simulated time and cycles for this excerpt. To study a complete workload,
[collect a trace](docs/nvidia.md#workflow) on an NVIDIA GPU.

## Devices

| Model | Architecture | Select with | Coverage |
| --- | --- | --- | --- |
| AMD MI300X | CDNA3 | `-gpu=mi300x` | Default AMD device |
| AMD MI355X | CDNA4 | `-gpu=mi355x` | Selected Tier 1 and 2 kernels, [preliminary timing](docs/mi355x.md) |
| NVIDIA H100 PCIe | Hopper | `-device H100` | Default NVIDIA device, [calibration and limits](docs/nvidia.md#timing-accuracy) |
| NVIDIA A100 | Ampere | `-device A100` | Experimental, uncalibrated |
| AMD R9 Nano | GCN3 | `-gpu=r9nano` | Deprecated |

AMD samples infer the ISA from `-gpu`. Some older samples require R9 Nano.
The [wafer-scale model](amd/samples/runner/timingconfig/waferscale/) is available for research.

## Workloads

The five tiers group workloads by purpose. In [AMD samples](amd/samples/),
look up a program by name. On NVIDIA, use the same replay command for every tier
and point `-trace-dir` at the workload’s trace.

| Tier | Focus | AMD sample | NVIDIA workload source |
| --- | --- | --- | --- |
| 1 | Microbenchmarks | [Strided read](amd/samples/strided_read/) | [Memory and instruction tests](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier1) |
| 2 | Applications | [ATAX](amd/samples/atax/) | [PolyBench and Rodinia](nvidia/benchmarks/) |
| 3 | Library kernels | [hipBLASLt GEMM](amd/samples/hipblaslt_gemm/) | [cuBLAS, cuDNN and CUTLASS](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier3) |
| 4 | GPU DSLs | [Triton, TLX and FlyDSL](amd/samples/tier4/) | [Triton](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier4) |
| 5 | LLM inference | [TinyStories](amd/samples/tinystories_inference/) and [SmolLM2](amd/samples/smollm2_inference/) | [Small prefill models](https://github.com/sarchlab/gpu_benchmarks/tree/main/tier5) |

See the [AMD kernel catalog](amd/benchmarks/tier4/) and [inference guide](amd/benchmarks/tier5/)
for required downloads. The [NVIDIA calibration workloads](https://github.com/sarchlab/gpu_benchmarks/pull/261)
use miniature models for prefill only.

## Accuracy and validation

**AMD MI300X** · [Release calibration report](https://sarchlab-calibration-report.netlify.app/?project=mgpusim)

[![MI300X v5.7.2 partial P50 error 9.53%](https://img.shields.io/badge/MI300X%20v5.7.2%20partial%20P50%20error-9.53%25-blue)](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2)
[![P90 error 31.3%](https://img.shields.io/badge/P90%20error-31.3%25-blue)](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2)
[![Spearman 0.9949](https://img.shields.io/badge/Spearman-0.9949-blue)](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2)

*[MI300X snapshot](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2) · 1,088 paired program configurations · Full benchmarks · Dec 16, 2026*
<!-- Snapshot taken on 2026-12-16 at 22:34 UTC while the v5.7.2 calibration run was still in progress. -->

**NVIDIA H100 PCIe** · [H100 calibration results](https://github.com/sarchlab/gpu_benchmarks/pull/261)

Across 85 benchmarks and 922 configurations, the median symmetric error was
19.9% and the mean was 60.2% using raw Nsight Systems timings with equal weight
per benchmark. The workload sets and aggregation differ from the MI300X report.
See [H100 modeling limits](docs/nvidia.md#timing-accuracy) before interpreting inference results.

## Documentation

- **AMD** · [Write an experiment](docs/writing-experiments.md) · [Runtime and benchmarks](docs/runtime-and-benchmark-steps.md) · [Page migration](docs/page-migration.md)
- **NVIDIA** · [Trace collection and replay](docs/nvidia.md) · [Model limitations](docs/nvidia.md#timing-accuracy)
- **Research** · [Release calibration](gpu_perf_scripts/calibration/release/) · [Publications](docs/publications.md) · [Discussions](https://github.com/sarchlab/mgpusim/discussions)

## Citation

If you use MGPUSim in your research, please cite the ISCA 2019 paper,
[doi:10.1145/3307650.3322230](https://doi.org/10.1145/3307650.3322230).

<details>
<summary>BibTeX</summary>

```bibtex
@inproceedings{sun19mgpusim,
    author = {Sun, Yifan and Baruah, Trinayan and Mojumder, Saiful A. and Dong, Shi and Gong, Xiang and Treadway, Shane and Bao, Yuhui and Hance, Spencer and McCardwell, Carter and Zhao, Vincent and Barclay, Harrison and Ziabari, Amir Kavyan and Chen, Zhongliang and Ubal, Rafael and Abell\'{a}n, Jos\'{e} L. and Kim, John and Joshi, Ajay and Kaeli, David},
    title = {MGPUSim: Enabling Multi-GPU Performance Modeling and Optimization},
    year = {2019},
    isbn = {9781450366694},
    publisher = {Association for Computing Machinery},
    address = {New York, NY, USA},
    url = {https://doi.org/10.1145/3307650.3322230},
    doi = {10.1145/3307650.3322230},
    booktitle = {Proceedings of the 46th International Symposium on Computer Architecture},
    pages = {197–209},
    numpages = {13},
    keywords = {simulation, multi-GPU systems, memory management},
    location = {Phoenix, Arizona},
    series = {ISCA '19}
}
```

</details>

## License

[MIT](LICENSE) © Project Akita Developers.

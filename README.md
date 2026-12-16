# MGPUSim

![GitHub Discussions](https://img.shields.io/github/discussions/sarchlab/mgpusim)
[![MGPUSim Test](https://github.com/sarchlab/mgpusim/actions/workflows/mgpusim_test.yml/badge.svg)](https://github.com/sarchlab/mgpusim/actions/workflows/mgpusim_test.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/sarchlab/mgpusim/v5.svg)](https://pkg.go.dev/github.com/sarchlab/mgpusim/v5)
[![Go Report Card](https://goreportcard.com/badge/github.com/sarchlab/mgpusim/v5)](https://goreportcard.com/report/github.com/sarchlab/mgpusim/v5)

MGPUSim is a GPU simulator built on the [Akita](https://github.com/sarchlab/akita)
framework. It runs real GPU kernel binaries as fast functional emulation or as
cycle-accurate timing simulation, on one GPU or on several. This README covers
MGPUSim v5, the Go module `github.com/sarchlab/mgpusim/v5`.

> [!WARNING]
> **The R9 Nano model (`-gpu=r9nano`, GCN3) is deprecated.** The samples now
> run CDNA3 on the MI300X by default. The R9 Nano still works when you select
> it, and its timing runs print a deprecation warning. Scripts that relied on
> the old defaults can add `-gpu=r9nano`, which also selects GCN3.

## Devices

| Device | Flags | ISA | Status |
| --- | --- | --- | --- |
| AMD Instinct MI300X | `-arch=cdna3 -gpu=mi300x` | CDNA3 (gfx942) | **Default and recommended.** Compared with hardware on every stable release. |
| AMD Instinct MI355X | `-arch=cdna4 -gpu=mi355x` | CDNA4 (gfx950) | **Initial.** Limited scope, see below. |
| AMD Radeon R9 Nano | `-arch=gcn3 -gpu=r9nano` | GCN3 (gfx803) | **Deprecated.** Kept for compatibility. |
| Wafer-scale GPU | `-gpu=waferscale` | GCN3 | Research mesh of R9 Nano based tiles. See its [README](amd/samples/runner/timingconfig/waferscale/README.md). |
| NVIDIA H100 and A100 | separate [`nvidia`](nvidia/README.md) command | SASS traces | **Experimental.** Not validated against hardware. |

`-arch` selects the ISA. For a benchmark with several kernel images it also
selects a compatible binary where one is available. `-gpu` picks the timing
platform. With neither flag a sample runs CDNA3 on the MI300X, in emulation
too. One flag is enough because the other follows it. `-gpu=mi355x` infers
`cdna4`, `-gpu=r9nano` and `-gpu=waferscale` infer `gcn3`, and `-arch=gcn3`
infers `r9nano`. `-arch` also accepts `gfx942` and `gfx950`. An explicit pair
is always used exactly as given, so commands that pass both flags behave as
they did before. The two flags are not checked against each other. Some legacy
samples embed one fixed kernel image and ignore `-arch`. Run them on the device
that matches their kernel, which can mean adding `-gpu=r9nano`.

MI355X support is a first CDNA4 port, so treat its timing results as
preliminary. It targets the 10 Tier 1 and 34 Tier 2 benchmarks that have gfx950
kernels. Scheduling, instruction latencies, cache and TLB behavior and most
other timing parameters come from the MI300X model as starting assumptions for
calibration. The model uses a fixed 1,875 MHz clock, while the hardware
reference ran with dynamic clocks. See the [MI355X timing model](docs/mi355x.md).
Most multi-GPU acceptance cases still target the R9 Nano.

## Quick start

Install the Go version named in [go.mod](go.mod), currently 1.27 or newer. No
GPU is needed because the sample embeds its kernels. From the repository root,
run FIR on the MI300X timing model.

```sh
go run ./amd/samples/fir -timing -verify -length=1024 -disable-rtm -metric-file-name=fir
```

`-timing` selects timing simulation, and without it the sample runs functional
emulation. `-verify` compares the GPU output with a CPU reference.
`-disable-rtm` skips the AkitaRTM monitoring portal. `-metric-file-name=fir`
writes `fir.sqlite3` instead of `akita_sim_<id>.sqlite3`.

The run logs a line ending in `Passed!` and writes its metrics to SQLite, not
CSV. Read the simulated kernel time in seconds with the `sqlite3` tool.

```sh
sqlite3 fir.sqlite3 "SELECT Location, Value FROM mgpusim_metrics WHERE What = 'kernel_time'"
```

The `Driver` row is the kernel busy time across all GPUs. Each
`CommandProcessor` row is the kernel busy time of one GPU. Functional emulation
reports no timing metrics.
Every sample in [amd/samples](amd/samples) shares these flags. Run one with
`-h` to list them. The most useful ones are `-gpus=1,2` for several GPUs,
`-unified-gpus=1-4` to present several GPUs as one, `-use-unified-memory` for
memory whose pages [migrate between GPUs](docs/page-migration.md), `-parallel`
for the parallel engine and `-report-all` for instruction, cache, TLB, RDMA and
DRAM statistics.

## Benchmarks and calibration

Workloads live in [amd/benchmarks](amd/benchmarks). The calibration suite
groups them into five tiers that follow
[GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks).

| Tier | Workloads | Kernel targets |
| --- | --- | --- |
| 1 | Microbenchmarks for dispatch, arithmetic throughput, memory and LDS | CDNA3, and 10 of them on CDNA4 |
| 2 | Applications from HeteroMark, PolyBench, Rodinia, SHOC, Parboil, ALTIS and Tango | CDNA3, and 34 of them on CDNA4 |
| 3 | ROCm library kernels such as [hipBLASLt](amd/benchmarks/hipblaslt/README.md), [rocBLAS](amd/benchmarks/rocblas/README.md), [MIOpen](amd/benchmarks/miopen/README.md) and [AITER](amd/benchmarks/aiter/README.md) | CDNA3 |
| 4 | [GPU DSL kernels](amd/benchmarks/tier4/README.md) from Triton, FlyDSL and TLX | CDNA3 |
| 5 | [TinyStories and SmolLM2 inference](amd/benchmarks/tier5/README.md) | CDNA3 |

Tiers 3 to 5 run pinned gfx942 objects that you download first. GCN3 kernels
exist for the original OpenCL workloads, mainly AMD APP SDK, HeteroMark and
SHOC. Compare devices on like-for-like configurations, with the same benchmark
and arguments, and note that the kernel a benchmark runs can differ by target.
[MI300X benchmark parity](docs/mi300x-v1.1-benchmark-parity.md) lists sample
arguments for recorded hardware cases.

Every stable release runs the
[AMD Release Calibration workflow](.github/workflows/mi300x_release_calibration.yml).
It simulates the MI300X and MI355X reference configurations and pairs each
kernel dispatch with the median hardware measurement. Results appear in the
[calibration report](https://sarchlab-calibration-report.netlify.app/) under
the run key `mgpusim-<device>-<tag>`. Micro benchmarks holds Tier 1. Full
benchmarks holds Tiers 2 to 5 and is the headline group. See
[Release calibration](gpu_perf_scripts/calibration/release/README.md) and the
[MI355X reference](gpu_perf_scripts/calibration/mi355x/README.md).

## Writing your own experiment

The old `samples/experiment` template no longer exists. An experiment is a
small `main` package in your own Go module. Copy a sample such as
[amd/samples/fir/fir.go](amd/samples/fir/fir.go), pick the benchmark and
problem size, and run `go mod tidy`. Every sample follows the same steps.
`sample.ParseConfig()` reads the shared flags, `config.Build()` creates the
platform, and `runner.New` runs the benchmarks you add to it.

To change the hardware, build the platform with `timingconfig.MakeBuilder()`
and pass the runtime it returns to `runner.New`. To change a device model or a
component, work in a fork and point your module at it with a `replace`
directive. See [Runtime and benchmark steps](docs/runtime-and-benchmark-steps.md).
More documentation is on the [Akita website](https://akitasim.dev/docs/mgpusim/intro).
Please raise an issue if you need documentation on a specific aspect.

To build against a modified Akita, clone it next to this repository and run
`go mod edit -replace github.com/sarchlab/akita/v5=../akita`. Do not commit
that directive. Components must follow the
[Akita v5 architecture rules](https://github.com/sarchlab/akita/blob/main/doc/architecture.md).

## Checkpoints

A checkpoint must restore exactly when the same executable loads it on the same
platform. Across executables or configuration changes, restoration is best
effort. A checkpoint that loads is used, and otherwise loading reports an
error. Checkpoints have no version or configuration-hash gates. Save only
between host rounds, which `Runner.SaveCheckpoint` enforces. AMD dispatch
snapshots retain code object metadata and the dispatch packet but no executable
bytes, which stay owned by the runtime and storage resources. See
[Akita v5 migration and checkpoints](docs/akita-v5-rc2.md) and
[NVIDIA checkpoint ownership](nvidia/README.md#topology-configuration-and-checkpoints).

## Contributing

- If you find a bug, such as inaccurate modeling or a wrong emulation result,
  or need a new feature, please raise an issue.
- If you want to add a feature or fix a bug, create a pull request.
- There is no style requirement beyond the default Go style. Before you mark a
  pull request ready, run `gofmt`, `go build ./...`,
  `ginkgo -r --skip-package=mccl,amd/tests/pagemigration` and
  `golangci-lint run ./... --timeout=10m`.

## Citation

If you use MGPUSim in your research, please cite our ISCA '19 paper.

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

Papers that use MGPUSim

* Dynamic GMMU Bypass for Address Translation in Multi-GPU Systems
* Valkyrie: Leveraging Inter-TLB Locality to Enhance GPU Performance
* MGPU-TSM: A Multi-GPU System with Truly Shared Memory
* Griffin: Hardware-Software Support for Efficient Page Migration in Multi-GPU Systems
* HALCONE: A Hardware-Level Timestamp-based Cache Coherence Scheme for Multi-GPU systems
* Priority-Based PCIe Scheduling for Multi-Tenant Multi-GPU Systems
* Exploiting Adaptive Data Compression to Improve Performance and Energy-efficiency of Compute Workloads in Multi-GPU Systems

## License

[MIT](LICENSE) © Project Akita Developers.

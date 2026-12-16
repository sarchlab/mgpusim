# MGPUSim

[![MGPUSim Test](https://github.com/sarchlab/mgpusim/actions/workflows/mgpusim_test.yml/badge.svg)](https://github.com/sarchlab/mgpusim/actions/workflows/mgpusim_test.yml)
[![MI300X v5.7.2 partial P50 error 9.53%](https://img.shields.io/badge/MI300X%20v5.7.2%20partial%20P50%20error-9.53%25-blue)](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2)
[![P90 error 31.3%](https://img.shields.io/badge/P90%20error-31.3%25-blue)](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2)
[![Spearman 0.9949](https://img.shields.io/badge/Spearman-0.9949-blue)](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2)
[![Go Reference](https://pkg.go.dev/badge/github.com/sarchlab/mgpusim/v5.svg)](https://pkg.go.dev/github.com/sarchlab/mgpusim/v5)

*[MI300X snapshot](https://sarchlab-calibration-report.netlify.app/?run=mgpusim-mi300x-v5.7.2) · 1,088 paired program configurations · Full benchmarks · Dec 16, 2026*
<!-- Snapshot taken on 2026-12-16 at 22:34 UTC while the v5.7.2 calibration run was still in progress. -->

MGPUSim is a GPU simulator for computer architecture research, written in Go
on the [Akita](https://github.com/sarchlab/akita) framework. It runs unmodified
AMD GPU kernel binaries as fast functional emulation or as cycle-level timing
simulation, and its timing is compared with real hardware.

## What can you do with MGPUSim?

- Evaluate a new cache, TLB, memory or scheduling design on real GPU workloads.
- Study multi-GPU systems, including shared memory and page migration.
- Characterize workloads with per-kernel times and cache and TLB statistics.

<p align="center">
  <a href="docs/overview.svg"><img src="docs/overview.svg" alt="An AMD kernel binary and a Go host program run in MGPUSim through functional emulation or timing simulation, which share the same instruction logic. Program output can optionally be verified against a CPU result. Simulated kernel time is compared with hardware time in a schematic chart." width="900"></a>
</p>

## Quick start

Install Go 1.27 or newer, then run the FIR sample on the MI300X timing model.
No GPU is needed.

```sh
git clone https://github.com/sarchlab/mgpusim.git
cd mgpusim
go run ./amd/samples/fir -timing -verify -disable-rtm -metric-file-name=fir
```

The log ends with a line that says `Passed!` when the GPU output matches the
CPU reference. Read the simulated kernel time from `fir.sqlite3`.

```sh
sqlite3 -header -column fir.sqlite3 "
  SELECT Location, round(Value * 1e6, 3) AS time_us
  FROM mgpusim_metrics
  WHERE What = 'kernel_time';"
```

The `Driver` row is the kernel busy time across all GPUs, and the
`GPU[1].CommandProcessor` row is the kernel busy time of that GPU.

## Devices

`-gpu` selects the device and infers its ISA, so one flag is enough.

| Device | Flag | ISA | Status |
| --- | --- | --- | --- |
| AMD Instinct MI300X | `-gpu=mi300x` | CDNA3 | Default. Calibrated against hardware. |
| AMD Instinct MI355X | `-gpu=mi355x` | CDNA4 | Initial. Times are preliminary. |
| AMD Radeon R9 Nano | `-gpu=r9nano` | GCN3 | Deprecated. |
| Wafer-scale GPU | `-gpu=waferscale` | GCN3 | Research model. |
| NVIDIA H100 and A100 | [`nvidia`](nvidia/README.md) command | SASS traces | Experimental. |

The MI355X model inherits most timing parameters from the MI300X model. Some
older samples embed one fixed kernel image and can need `-gpu=r9nano`.

## Workloads

| Tier | Workloads | Kernels |
| --- | --- | --- |
| 1 | Microbenchmarks | CDNA3, part on CDNA4 |
| 2 | HeteroMark, PolyBench, Rodinia, SHOC, Parboil, ALTIS and Tango | CDNA3, part on CDNA4 |
| 3 | ROCm library kernels | CDNA3 |
| 4 | [GPU DSL kernels](amd/benchmarks/tier4/README.md) | CDNA3 |
| 5 | [Small language model inference](amd/benchmarks/tier5/README.md) | CDNA3 |

Tiers 3 to 5 need device objects that you download first. A benchmark can run
a different kernel on each device, so compare devices on the same benchmark
and arguments.

## Documentation

- [Writing experiments](docs/writing-experiments.md)
- [Runtime and benchmark steps](docs/runtime-and-benchmark-steps.md)
- [Page migration](docs/page-migration.md)
- [MI355X timing model](docs/mi355x.md)
- [MI300X benchmark parity](docs/mi300x-v1.1-benchmark-parity.md)
- [Building gfx942 kernels](docs/gfx942-kernel-build.md)
- [Release calibration](gpu_perf_scripts/calibration/release/README.md)
- [Publications](docs/publications.md)
- [Discussions](https://github.com/sarchlab/mgpusim/discussions)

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

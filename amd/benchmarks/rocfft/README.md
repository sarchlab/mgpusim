# rocFFT complex forward transforms on MI300X

This Tier 3 sample runs the original gfx942 code objects selected by
[GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/0489a9e74e5425d5063e4090fc493fe814120ae7/tier3/rocfft).
All transforms are FP32, unnormalized, interleaved and out of place. The
29 [cases](cases.tsv) cover the following powers of two:

| Rank | Size along each axis | Batch count |
|---|---|---|
| 1 | 16 to 4,096 | 1 or 8 |
| 2 | 4 to 128 | 1 |
| 3 | 2 to 32 | 1 |

## Run

From the repository root, follow the [build prerequisites](../../../README.md)
and then run these commands:

```sh
export ROCFFT_CATALOG="$(mktemp -d)"
curl -fsSL --retry 3 -o "$ROCFFT_CATALOG/images.tar.gz" \
  https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/rocfft-10.2-gfx942.tar.gz
echo "41d13dd5fa96667f2970960d45edf65c6a7e292e6b7068f9936a2beeccdfd6b0  $ROCFFT_CATALOG/images.tar.gz" | shasum -a 256 -c -
tar -xzf "$ROCFFT_CATALOG/images.tar.gz" -C "$ROCFFT_CATALOG"
go test ./amd/benchmarks/rocfft -count=1
go build -o /tmp/rocfft ./amd/samples/rocfft
/tmp/rocfft -gpu mi300x -arch cdna3 -verify -size 64 -rank 1 -batch-count 8
/tmp/rocfft -gpu mi300x -arch cdna3 -verify -size 16 -rank 2 -batch-count 1 -timing -disable-rtm
```

## Plan and verification

The Go host generates the real and imaginary inputs from the flat element
index and seeds 1 and 2. It initializes output to NaNs so an unwritten bin
fails verification. The CPU reference uses an independent separable direct
DFT in complex double precision. Every output must satisfy
`abs(actual - expected) <= 5e-5 * (1 + sqrt(points) + abs(expected))`,
where `points` is the number of elements in one transform.

The 25 pinned objects supply 40 measured launches across 29 configurations.
The compressed solution catalog binds each plan to a sequence of launches.
It records kernel symbols, object digests, launch geometry, explicit scalar
arguments and named pointer relocations. The host builds the device tables
locally from the selected plan's lengths, strides and radix lists.
For each Stockham stage after the first, the host generates factors in
the order used by rocFFT's `twiddle_gen_radices` kernel. For a stage of
radix `r` and cumulative length `L`, iterate over `k = 0..L/r-1` and then
`j = 1..r-1`, storing `exp(-2πi jk/L)` as pairs of FP32 values.

## Release calibration

The default release runs four series, each with a 5.5-hour limit. For
each dispatch position, the reference uses the median duration of seven
verified rocprofv3 kernel traces after vector-add warmup at a requested
1,680 MHz. Plan setup and table generation are outside the measured
region. To regenerate the reference from the hardware collector output:

```sh
python3 gpu_perf_scripts/calibration/release/build_rocfft_reference.py \
  --revision 0489a9e74e5425d5063e4090fc493fe814120ae7 --dispatches measurements.jsonl \
  --output gpu_perf_scripts/calibration/release/mi300x-rocfft.json.gz
```

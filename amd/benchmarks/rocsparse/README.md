# rocSPARSE FP32 CSR products on MI300X

The [88 configurations](cases.tsv) use native rocSPARSE kernels from
[GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/2065d2d04cc4455b674fd9eb1af315b4ccca67c4/tier3/rocsparse).
Each computes C = AB. A is square, with zero-based 32-bit CSR indices
and exactly five entries per row on average. The banded rows each have
five entries. Irregular row lengths repeat 1, 8, 3, 8, 2, 8, 4, 6.

| Operation | RHS | Size | Configurations |
|---|---|---|---:|
| spmv | 1 | 32–2,048 | 24 |
| spmm | 16 or 64 | 32–2,048 | 48 |
| spgemm_numeric | 0 (CSR B) | 32–512 | 16 |

Dense B and C use row-major storage. Sparse B has two entries per row.
A and B are generated locally, with the same deterministic index hash as
the hardware benchmark. The numeric SpGEMM case assumes a precomputed
symbolic product. The Go host takes the sorted union of reachable columns
for each row of C, then initializes all values to zero. Each output row
has at most 16 entries, so all rows belong to group zero and no row
permutation is needed. Hardware and simulation both exclude symbolic work
from the reported durations.

## Run

From the repository root after installing the [prerequisites](../../../README.md):

```sh
export ROCSPARSE_CATALOG="$(mktemp -d)"
curl -fsSL --retry 3 -o "$ROCSPARSE_CATALOG/images.tar.gz" \
  https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/rocsparse-10.2-gfx942.tar.gz
echo "ecf80f2083784cc195ca6fa05b9c000440c8af407cdf61c9a3bcfad0d2d861cd  $ROCSPARSE_CATALOG/images.tar.gz" | shasum -a 256 -c -
tar -xzf "$ROCSPARSE_CATALOG/images.tar.gz" -C "$ROCSPARSE_CATALOG"
go test ./amd/benchmarks/rocsparse -count=1
go build -o /tmp/rocsparse ./amd/samples/rocsparse
/tmp/rocsparse -gpu mi300x -arch cdna3 -verify -size 64 -operation spmv -pattern banded -rhs 1
/tmp/rocsparse -gpu mi300x -arch cdna3 -verify -size 32 -operation spmm -pattern irregular -rhs 16
/tmp/rocsparse -gpu mi300x -arch cdna3 -verify -size 32 -operation spgemm_numeric -pattern banded -rhs 0 -timing -disable-rtm
```

Verification compares every value and, for sparse output, the row offsets
and column indices. Every product is an exact multiple of 1/256 and
the short row sums are exactly representable in FP32.

## Timed stages

SpMV and SpMM run the row-split compute kernel. SpGEMM scores only
the numeric computation. The MI300X runtime dispatches a separate
`__amd_rocclr_copyBuffer` to fetch 48 bytes of row-group metadata
from the workspace before each numeric kernel. It synchronizes with
the host before dispatching the selected solver. The benchmark
collector archives these 112 copies separately. Their medians are
in the reference's `excluded_runtime` metadata, outside the calibration
series. The simulator uses the selected solver directly and does not
model this host round trip.

The kernel catalog stores launch geometry, code-object hashes, zeroed
pointer slots, and scalar arguments. SpMV's second row pointer is an
alias four bytes into A's row array. SpMV and SpMM append implicit
launch dimensions. SpGEMM consumes only explicit arguments.

The LDS model serializes updates by ascending lane within each bank
grant and publishes compare-and-store return values at completion.
The transfer model counts an address, comparison and replacement
dword per lane. This approximates contention and does not establish
hardware arbitration order or atomic throughput.

## Calibration

Each of the eight series has a separate 5.5-hour release job. The reference
uses the median dispatch duration of seven verified rocprofv3 kernel traces
after vector-add warmup at a requested 1,680 MHz. Generate it from the
GPU Benchmarks collector's output with:

```sh
python3 gpu_perf_scripts/calibration/release/build_rocsparse_reference.py \
  --revision 2065d2d04cc4455b674fd9eb1af315b4ccca67c4 --dispatches measurements.jsonl --runtime runtime.jsonl \
  --output gpu_perf_scripts/calibration/release/mi300x-rocsparse.json.gz
```

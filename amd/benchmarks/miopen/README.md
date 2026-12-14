# MIOpen forward inference on MI300X

This Tier 3 sample runs the original gfx942 kernels selected by
[GPU Benchmarks](https://github.com/sarchlab/gpu_benchmarks/tree/85b2340773b31d31edc0762da4c1c388f5801495/tier3/miopen).
Each row in [cases.tsv](cases.tsv) specifies one FP32 operation on a
single square or cubic input. There are 12 spatial sizes per series.

| Operation | Input → output channels | Filter | Solver |
|---|---|---|---|
| conv2d | 16 → 16 | 1 or 3 | direct, implicit_gemm |
| conv3d | 4 → 8 | 3 | direct, implicit_gemm |
| batchnorm | 16 → 16 | 0 | native |

Direct convolution uses MIOpen's naive solver 85. The implicit GEMM
series use Composable Kernel solutions 137 (2D) and 138 (3D). Each such
case launches three input layout transforms, the convolution and the
output transform. Spatial batch normalization and direct convolution
each launch once. The Go host generates NCHW or NCDHW inputs locally.
Verification checks every output against a CPU calculation with tolerance
`1e-5 * (1 + abs(reference))`.

## Run

Use the [repository build prerequisites](../../../README.md), then
run these commands at the repository root.

```sh
export MIOPEN_CATALOG="$(mktemp -d)"
curl -fsSL --retry 3 -o "$MIOPEN_CATALOG/images.tar.gz" \
  https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/miopen-10.2-gfx942.tar.gz
echo "4324ffc90e08831b2016e86b567ec01a3e79c83aaa74c79d1a0122f4f07f76a6  $MIOPEN_CATALOG/images.tar.gz" | shasum -a 256 -c -
tar -xzf "$MIOPEN_CATALOG/images.tar.gz" -C "$MIOPEN_CATALOG"
go test ./amd/benchmarks/miopen -count=1
go build -o /tmp/miopen ./amd/samples/miopen
/tmp/miopen -gpu mi300x -arch cdna3 -verify -operation conv2d -size 8 -kernel-size 1 -solver direct
/tmp/miopen -gpu mi300x -arch cdna3 -verify -operation conv3d -size 4 -kernel-size 3 -solver implicit_gemm -timing -disable-rtm
/tmp/miopen -gpu mi300x -arch cdna3 -verify -operation batchnorm -size 8 -kernel-size 0 -solver native
```

## Dispatch selection

The embedded catalog pins each selected entry, grid, workgroup, object
SHA-256 and explicit arguments. Kernels reload their arguments from
the simulated address space. The direct and batch normalization objects
declare implicit launch dimensions after their explicit arguments.
The transpose and CK objects only consume explicit arguments. Workspace
slices use offsets relative to one allocation per operation. For CK
by-value structs, only the byte ranges read by the selected kernel's
scalar loads were retained. Unused fields are zero. A second capture in
a separate process gave identical sanitized arguments for all 180
implicit GEMM dispatches.

The catalog contains no tensor data or timing results. The nine code
objects are fetched only for MIOpen jobs. The 32×32×2 FP32 MFMA uses
the existing matrix tile execution and VALU timing model. Reciprocal
square root uses host FP64 arithmetic. Neither instruction was tuned
against the recorded durations.

## Calibration

The direct and native cases were measured at GPU Benchmarks
`e47ba7e147ae968715f9c1c3d0063e03008a1e9e` and labeled with the solver
field introduced in `85b2340773b31d31edc0762da4c1c388f5801495` for
the implicit GEMM sweep. The final collector permits overlapping
timestamps for ordered dispatches within synchronized markers.
Each of the 228 dispatch timings is the median of seven individual
kernel traces after vector-add warmup at a requested 1680 MHz. Their
sum may exceed elapsed device time. Default release CI schedules
seven series with 5.5 hours per series.

To regenerate the reference from the two labeled JSONL captures:

```sh
cat direct-and-native.jsonl implicit-gemm.jsonl > measurements.jsonl
python3 gpu_perf_scripts/calibration/release/build_miopen_reference.py \
  --dispatches measurements.jsonl \
  --revision 85b2340773b31d31edc0762da4c1c388f5801495 \
  --baseline-revision e47ba7e147ae968715f9c1c3d0063e03008a1e9e \
  --collector-revision 16262843de3ae630f76903a1c244686a05b14521 \
  --output gpu_perf_scripts/calibration/release/mi300x-miopen.json.gz
```

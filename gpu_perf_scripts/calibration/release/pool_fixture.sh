#!/usr/bin/env bash
# Run from the worker-local cache for this sample. Write only environment
# entries to the private file read by sample_build.prepare().
set -euo pipefail
SAMPLE=$1
export GITHUB_ENV="$PWD/env"
scripts="$GITHUB_WORKSPACE/gpu_perf_scripts/calibration/release"

verify() {
  if command -v sha256sum >/dev/null; then
    sha256sum -c -
  else
    shasum -a 256 -c -
  fi
}

if [[ "$SAMPLE" == hipblaslt_gemm ]]; then
  curl -fsSL --retry 3 -o kernels.tar \
    https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/hipblaslt-10.2-gfx942.tar
  echo '1c49a6812ebff08d0ea7f0947ce0359349e4ba04f80f66c69722c1486dfe61e6  kernels.tar' | verify
  mkdir bundled
  tar -xf kernels.tar -C bundled
  if [[ ${MGPUSIM_LAB_WORKER:-} != 1 ]]; then
    python3 -m pip install zstandard==0.23.0
  fi
  python3 "$GITHUB_WORKSPACE/amd/benchmarks/hipblaslt/extract.py" bundled gfx942
  echo "HIPBLASLT_CATALOG=$PWD/gfx942" >> "$GITHUB_ENV"
  rm -r kernels.tar bundled
elif [[ "$SAMPLE" == aiter_* ]]; then
  operation="${SAMPLE#aiter_}"
  catalog="$GITHUB_WORKSPACE/amd/benchmarks/aiter/$operation/kernels.json"
  # The prebuilt Python runtime is available even on nodes without jq.
  metadata=$(python3 -c '
import json, sys
catalog = json.load(sys.stdin)
print(catalog["sha256"], catalog.get("upstream") or "")
' < "$catalog")
  read -r digest url <<< "$metadata"
  image="$PWD/$SAMPLE.hsaco"
  if [ -z "$url" ]; then
    asset="${SAMPLE//_/-}-gfx942-${digest:0:12}.hsaco"
    url="https://github.com/sarchlab/gpu_benchmarks/releases/download/tier3-kernels-v1/$asset"
  fi
  curl -fsSL --retry 3 -o "$image" "$url"
  echo "$digest  $image" | verify
  name=$(echo "$SAMPLE" | tr '[:lower:]' '[:upper:]')
  echo "${name}_HSACO=$image" >> "$GITHUB_ENV"
elif [[ "$SAMPLE" == tier5 ]]; then
  if [[ ! -e env ]]; then
    export RUNNER_TEMP=$PWD GITHUB_OUTPUT=$PWD/version
    MGPUSIM_TIER5_ID="$3" python3 "$scripts/prepare_tier5.py" "$2"
    revision=$(sed -n 's/^revision=//p' version)
    # A plain archive needs no particular git version on the worker.
    curl -fsSL --retry 3 -o source.tar.gz \
      "https://github.com/sarchlab/gpu_benchmarks/archive/$revision.tar.gz"
    mkdir source
    tar -xzf source.tar.gz -C source --strip-components=1 \
      "gpu_benchmarks-$revision/tier5"
    python3 -m venv weights
    weights/bin/python -m pip install -r source/tier5/llama_common/requirements.txt
    rm source.tar.gz tier5-10.2-gfx942.tar.gz
  fi
  # Other simulations can be reading these same weights and prompts.
  # Generate privately on the destination filesystem, then replace each
  # complete file atomically without truncating any reader's open file.
  stage=$(mktemp -d "$PWD/gfx942/.weights.XXXXXXXX")
  trap 'rm -rf "$stage"' EXIT
  weights/bin/python source/tier5/llama_common/weights.py --bundle "$stage" --ids "$3"
  mkdir -p gfx942/inputs
  mv -f "$stage"/inputs/* gfx942/inputs/
else
  RUNNER_TEMP=$PWD python3 "$scripts/prepare_gfx942.py" "$SAMPLE"
  rm "$SAMPLE-10.2-gfx942.tar.gz"
fi

# Executed by /bin/sh in a fresh task directory. Keep only the compact result.
set -eu
umask 077
case "${SLAIM_ARCH:-}" in
    arm64) tool_sha=${TOOL_SHA_ARM64:-}; bin_sha=${BIN_SHA_ARM64:-} ;;
    x86_64) tool_sha=${TOOL_SHA_X86_64:-}; bin_sha=${BIN_SHA_X86_64:-} ;;
    *) echo "Missing or unsupported SLAIM_ARCH" >&2; exit 1 ;;
esac
case "${MGPUSIM_DELIVERY:-}" in
    source) ;;
    prebuilt) : "${tool_sha:?Missing runtime digest}" "${bin_sha:?Missing executable digest}" ;;
    *) echo "Missing or unsupported delivery mode" >&2; exit 1 ;;
esac
work=$(mktemp -d "$PWD/build.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
cache="$HOME/.cache/mgpusim-slaim"
mkdir -p "$cache"
pull() {
    case "$1" in *[!0-9a-f]*) exit 1 ;; esac
    test "${#1}" -eq 64
    fp="$cache/$1"
    if ! cp "$fp" "$work/$2" 2>/dev/null || ! echo "$1  $work/$2" | sha256sum -c - >/dev/null; then
        printf 'Authorization: Bearer %s\n' "$SLAIM_JOB_TOKEN" |
            curl -fsS --retry 3 --max-time 240 -H @- -A MGPUSim-Calibration/5.8.0 \
                 -o "$work/$2" "$SLAIM_URL/api/jobs/$SLAIM_JOB_ID/inputs/$2"
        echo "$1  $work/$2" | sha256sum -c - >/dev/null
        tmp=$(mktemp "$cache/upload.XXXXXXXX")
        cp "$work/$2" "$tmp" && mv "$tmp" "$fp"
    fi
}
pull "$SOURCE_SHA" source.tar.gz
cd "$work"
tar -xzf source.tar.gz
if [ "$MGPUSIM_DELIVERY" = prebuilt ]; then
    pull "$tool_sha" "runtime-$SLAIM_ARCH.tar"
    pull "$bin_sha" "$SAMPLE-$SLAIM_ARCH.gz"
    tar -xf "runtime-$SLAIM_ARCH.tar"
    tar -xzf python.tar.gz
    test -x python/bin/python3
    gzip -dc "$SAMPLE-$SLAIM_ARCH.gz" > "$SAMPLE"
    chmod 700 "$SAMPLE"
    export PATH="$work/python/bin:$PATH" PYTHONNOUSERSITE=1
    python3 -I -c 'import zipfile,glob,sysconfig
for f in glob.glob("wheels/*.whl"): zipfile.ZipFile(f).extractall(sysconfig.get_path("purelib"))'
fi
export GITHUB_WORKSPACE="$work" MGPUSIM_LAB_WORKER=1 GOWORK=off

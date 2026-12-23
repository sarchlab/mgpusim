# Executed by /bin/sh in a fresh task directory. Keep only the compact result.
set -eu
umask 077
work=$(mktemp -d "$PWD/build.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
cache="$HOME/.cache/mgpusim-slaim"
mkdir -p "$cache"
pull() {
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
if [ -n "${TOOL_SHA:-}" ]; then
    pull "$TOOL_SHA" runtime.tar
    pull "$BIN_SHA" "$SAMPLE.gz"
    tar -xf runtime.tar
    tar -xzf python.tar.gz
    gzip -dc "$SAMPLE.gz" > "$SAMPLE"
    chmod 700 "$SAMPLE"
    export PATH="$work/python/bin:$PATH" PYTHONNOUSERSITE=1
    python3 -I -c 'import zipfile,glob,sysconfig
for f in glob.glob("wheels/*.whl"): zipfile.ZipFile(f).extractall(sysconfig.get_path("purelib"))'
fi
export GITHUB_WORKSPACE="$work" MGPUSIM_LAB_WORKER=1 GOWORK=off

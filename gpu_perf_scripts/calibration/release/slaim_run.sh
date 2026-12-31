# SLAIM stages copies in the task directory. Keep only the compact result.
set -eu
umask 077
task=$PWD
work=$(mktemp -d "$task/build.XXXXXXXX")
trap 'rm -rf "$work"; rm -f "$task/source.tar.gz" "$task/runtime.tar" "$task/sample.gz"' EXIT

verify() {
    case "$1" in ''|*[!0-9a-f]*) echo "Invalid digest for $2" >&2; exit 1 ;; esac
    test "${#1}" -eq 64
    printf '%s  %s\n' "$1" "$2" | if command -v sha256sum >/dev/null; then
        sha256sum -c -
    else
        shasum -a 256 -c -
    fi >/dev/null
}

case "${SLAIM_OS:-}/${SLAIM_ARCH:-}" in
    linux/arm64) tool_sha=${TOOL_SHA_LINUX_ARM64:-}; bin_sha=${BIN_SHA_LINUX_ARM64:-} ;;
    linux/x86_64) tool_sha=${TOOL_SHA_LINUX_X86_64:-}; bin_sha=${BIN_SHA_LINUX_X86_64:-} ;;
    macos/arm64) tool_sha=${TOOL_SHA_MACOS_ARM64:-}; bin_sha=${BIN_SHA_MACOS_ARM64:-} ;;
    macos/x86_64) tool_sha=${TOOL_SHA_MACOS_X86_64:-}; bin_sha=${BIN_SHA_MACOS_X86_64:-} ;;
    *) echo "Missing or unsupported SLAIM_OS or SLAIM_ARCH" >&2; exit 1 ;;
esac
verify "${SOURCE_SHA:-}" source.tar.gz
case "${MGPUSIM_DELIVERY:-}" in
    source) ;;
    prebuilt)
        verify "$tool_sha" runtime.tar
        verify "$bin_sha" sample.gz
        ;;
    *) echo "Missing or unsupported delivery mode" >&2; exit 1 ;;
esac

cd "$work"
tar -xzf ../source.tar.gz
if [ "$MGPUSIM_DELIVERY" = prebuilt ]; then
    tar -xf ../runtime.tar
    tar -xzf python.tar.gz
    test -x python/bin/python3
    gzip -dc ../sample.gz > "$SAMPLE"
    chmod 700 "$SAMPLE"
    export PATH="$work/python/bin:$PATH" PYTHONNOUSERSITE=1
    python3 -I -c 'import zipfile,glob,sysconfig
for f in glob.glob("wheels/*.whl"): zipfile.ZipFile(f).extractall(sysconfig.get_path("purelib"))'
fi
export GITHUB_WORKSPACE="$work" MGPUSIM_LAB_WORKER=1 GOWORK=off

# Executed by /bin/sh in a fresh task directory. Keep only the compact result.
set -eu
umask 077
work=$(mktemp -d "$PWD/build.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
cache="$HOME/.cache/mgpusim-slaim"
mkdir -p "$cache"
archive="$cache/$SOURCE_SHA.tar.gz"
if ! cp "$archive" "$work/src.tgz" 2>/dev/null || ! echo "$SOURCE_SHA  $work/src.tgz" | sha256sum -c - >/dev/null; then
    printf 'Authorization: Bearer %s\n' "$SLAIM_JOB_TOKEN" |
        curl -fsS --retry 3 --max-time 180 -H @- \
            -o "$work/src.tgz" "$SLAIM_URL/api/jobs/$SLAIM_JOB_ID/inputs/source.tar.gz"
    echo "$SOURCE_SHA  $work/src.tgz" | sha256sum -c - >/dev/null
    tmp=$(mktemp "$cache/upload.XXXXXXXX")
    cp "$work/src.tgz" "$tmp" && mv "$tmp" "$archive"
fi
unset SLAIM_JOB_TOKEN
tar -xzf "$work/src.tgz" -C "$work"
export GITHUB_WORKSPACE="$work" MGPUSIM_LAB_WORKER=1
export GOWORK=off
cd "$work"

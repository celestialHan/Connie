#!/bin/sh
set -eu
umask 077
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
target=${1:-linux/amd64}
version=${2:-dev}
output=${3:-"$root/tmp/releases"}
case "$target" in
    linux/amd64|linux/arm64|darwin/amd64|darwin/arm64) ;;
    *) printf 'Unsupported release target\n' >&2; exit 2 ;;
esac
case "$version" in
    ''|[!a-zA-Z0-9_-]*|*[!a-zA-Z0-9._-]*) printf 'Invalid release version\n' >&2; exit 2 ;;
esac
sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$@"
    else
        shasum -a 256 "$@"
    fi
}
mkdir -p "$output"
output=$(CDPATH='' cd -- "$output" && pwd)
scratch=$(mktemp -d "$output/.connie-release-XXXXXX")
trap 'rm -rf "$scratch"' EXIT
trap 'exit 1' HUP INT TERM
stage=$scratch/stage
mkdir "$stage"
(cd "$root" && CGO_ENABLED=0 GOOS=${target%/*} GOARCH=${target#*/} GOPROXY=off GOTOOLCHAIN=local \
    go build -mod=readonly -trimpath -buildvcs=false -ldflags "-X connie/internal/cli.version=$version" \
    -o "$stage/connie" ./cmd/connie)
printf '{"schema_version":1,"version":"%s","target":"%s"}\n' "$version" "$target" > "$stage/release.json"
(cd "$stage" && sha256 connie release.json > SHA256SUMS)
name="connie-$version-${target%/*}-${target#*/}.tar.gz"
# Keep AppleDouble metadata out of the three-file release format.
COPYFILE_DISABLE=1 tar -czf "$scratch/$name" -C "$stage" connie release.json SHA256SUMS
(cd "$scratch" && sha256 "$name" > "$name.sha256")
mv -f "$scratch/$name" "$scratch/$name.sha256" "$output/"
printf '%s\n' "$output/$name"

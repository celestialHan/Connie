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
    ''|.*|*[!a-zA-Z0-9._-]*) printf 'Invalid release version\n' >&2; exit 2 ;;
esac
mkdir -p "$output"
output=$(CDPATH='' cd -- "$output" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/bin" "$stage/local" "$stage/tests/integration" "$stage/contracts" "$stage/skills/collab"
cp "$root/package.json" "$root/package-lock.json" "$stage/"
cp "$root/contracts/collab-v1.schema.json" "$root/contracts/v1.schema.json" "$root/contracts/hash.mjs" "$stage/contracts/"
cp "$root/skills/collab/SKILL.md" "$stage/skills/collab/"
for file in "$root"/local/*.mjs; do
    case "$file" in *.test.mjs|*-smoke.mjs) ;; *) cp "$file" "$stage/local/";; esac
done
cp "$root/tests/integration/real-codex-l2.mjs" "$stage/tests/integration/"
cp "$root/scripts/connie" "$stage/connie"
cp "$root/scripts/install.sh" "$stage/install.sh"
chmod 755 "$stage/connie" "$stage/install.sh"
# npm verifies lockfile integrity against the local content-addressed cache.
(cd "$stage" && npm ci --offline --omit=dev --ignore-scripts --no-audit --no-fund)
(cd "$root" && CGO_ENABLED=0 GOOS=${target%/*} GOARCH=${target#*/} GOPROXY=off GOTOOLCHAIN=local \
    go build -mod=readonly -trimpath -buildvcs=false -o "$stage/bin/connie-server" ./server/cmd/connie-server)
printf '{"schema_version":1,"version":"%s","target":"%s"}\n' "$version" "$target" > "$stage/release.json"
rm -rf "$stage/node_modules/.bin"
cp "$root/scripts/release-manifest.mjs" "$stage/"
node "$root/scripts/release-manifest.mjs" create "$stage"
name="connie-$version-${target%/*}-${target#*/}.tar.gz"
archive=$(mktemp "$output/.connie-release-XXXXXX")
trap 'rm -rf "$stage"; rm -f "$archive"' EXIT
tar -czf "$archive" -C "$stage" .
mv -f "$archive" "$output/$name"
(cd "$output" && node "$root/scripts/release-manifest.mjs" hash "$name" > "$name.sha256")
printf '%s\n' "$output/$name"

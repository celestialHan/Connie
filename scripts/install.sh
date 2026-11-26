#!/bin/sh
set -eu
umask 077
if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
    printf 'Usage: install.sh ARCHIVE EXPECTED_SHA256 [INSTALL_ROOT]\n' >&2
    exit 2
fi
archive=$1
checksum=$2
destination=${3:-"${CONNIE_HOME:-$HOME/.connie}/bin"}
if ! command -v node >/dev/null 2>&1; then
    printf 'Install Node 24 and add it to PATH before installing Connie.\n' >&2
    exit 3
fi
# Authenticate the compressed archive before trusting any member or path.
if ! node -e 'const fs=require("fs"), crypto=require("crypto"), [p,h]=process.argv.slice(1); process.exit(/^[a-f0-9]{64}$/.test(h) && crypto.createHash("sha256").update(fs.readFileSync(p)).digest("hex")===h ? 0 : 3)' -- "$archive" "$checksum" >/dev/null 2>&1; then
    printf 'Release archive SHA256 mismatch or unreadable archive.\n' >&2
    exit 3
fi
mkdir -p "$destination"
destination=$(CDPATH='' cd -- "$destination" && pwd -P)
stage=$(mktemp -d "$destination/.connie-install-XXXXXX")
trap 'rm -rf "$stage"' EXIT
tar -xzf "$archive" -C "$stage"
if ! node "$stage/release-manifest.mjs" verify "$stage"; then
    printf 'Invalid release file manifest.\n' >&2
    exit 3
fi
version=$(node -e '
const fs=require("fs"), m=JSON.parse(fs.readFileSync(process.argv[1]));
const arch={x64:"amd64",arm64:"arm64"}[process.arch];
if (m.schema_version!==1 || m.target!==process.platform+"/"+arch ||
    !/^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$/.test(m.version)) process.exit(3);
console.log(m.version)
' "$stage/release.json") || { printf 'Release is incompatible with this OS or architecture.\n' >&2; exit 3; }
target="$destination/$version"
if [ -e "$target" ] || [ -L "$target" ]; then
    printf 'This version is already installed. Choose another installation root.\n' >&2
    exit 4
fi
if ! node -e 'require("fs").renameSync(process.argv[1], process.argv[2])' -- "$stage" "$target" >/dev/null 2>&1; then
    printf 'Cannot install this version in the requested directory. Check permissions and concurrent installs.\n' >&2
    exit 4
fi
printf '%s\n' "$target/connie"

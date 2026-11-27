#!/bin/sh
set -eu
umask 077
download=
stage=
trap 'if [ -n "$stage" ]; then rm -rf "$stage"; fi; if [ -n "$download" ]; then rm -rf "$download"; fi' EXIT
trap 'exit 1' HUP INT TERM

remote=false
case $# in
    0) remote=true ;;
    2|3) ;;
    *) printf 'Usage: install.sh [ARCHIVE EXPECTED_SHA256 [INSTALL_ROOT]]\n' >&2; exit 2 ;;
esac
if ! command -v node >/dev/null 2>&1; then
    printf 'Install Node 24 and add it to PATH before installing Connie.\n' >&2
    exit 3
fi
if "$remote"; then
    if ! node --input-type=module -e 'import "node:sqlite"; if (typeof import.meta.main !== "boolean") process.exit(1)' >/dev/null 2>&1; then
        printf 'Connie requires Node.js with node:sqlite and import.meta.main. Install Node 24 and add it to PATH.\n' >&2
        exit 3
    fi
    platform=$(node -p 'process.platform + "/" + process.arch')
    case "$platform" in
        darwin/x64|linux/x64) arch=amd64 ;;
        darwin/arm64|linux/arm64) arch=arm64 ;;
        *) printf 'Unsupported OS or Node architecture: %s\n' "$platform" >&2; exit 3 ;;
    esac
    os=${platform%/*}
    release=${CONNIE_VERSION:-latest}
    case "$release" in
        latest) route=latest/download ;;
        [!a-zA-Z0-9_-]*|*[!a-zA-Z0-9._-]*)
            printf 'Invalid CONNIE_VERSION. Use a release tag or latest.\n' >&2; exit 2 ;;
        *) route=download/$release ;;
    esac
    repo=${CONNIE_REPO:-celestialHan/Connie}
    base=${CONNIE_RELEASE_BASE_URL:-https://github.com/$repo/releases/$route}
    base=${base%/}
    protocol=$(node -e '
const base = process.argv[1];
if (base.startsWith("https://")) console.log("https");
else if (process.env.CONNIE_ALLOW_INSECURE_LOOPBACK === "1" &&
    !/\s/.test(base) &&
    /^http:\/\/(?:127\.0\.0\.1|localhost|\[::1\])(?::[0-9]+)?(?:\/[^\\?#]*)?$/.test(base)) console.log("http");
else process.exit(2);
' -- "$base") || {
        printf 'CONNIE_RELEASE_BASE_URL must use HTTPS. Only explicitly enabled loopback HTTP is allowed for tests.\n' >&2
        exit 2
    }
    fetch_release_file() {
        if [ "$protocol" = http ]; then
            set -- --noproxy '*' "$@"
        fi
        curl -q -fsSL --globoff --connect-timeout 15 --max-time 300 \
            --proto "=$protocol,https" --proto-redir '=https' "$@"
    }
    download=$(mktemp -d "${TMPDIR:-/tmp}/connie-download-XXXXXX")
    fetch_release_file "$base/SHA256SUMS.txt" -o "$download/SHA256SUMS.txt"
    selection=$(node -e '
const fs = require("fs");
const [file, release, os, arch] = process.argv.slice(1);
const suffix = "-" + os + "-" + arch + ".tar.gz";
const entries = fs.readFileSync(file, "utf8").split(/\r?\n/)
    .map(line => /^([a-f0-9]{64})  (connie-[a-zA-Z0-9_-][a-zA-Z0-9._-]*)$/.exec(line))
    .filter(entry => entry && entry[2].endsWith(suffix) &&
        (release === "latest" || entry[2] === "connie-" + release + suffix));
if (entries.length !== 1) process.exit(3);
console.log(entries[0][1], entries[0][2]);
' -- "$download/SHA256SUMS.txt" "$release" "$os" "$arch") || {
        printf 'SHA256SUMS.txt must contain one checksum for %s/%s (%s).\n' "$os" "$arch" "$release" >&2
        exit 3
    }
    checksum=${selection%% *}
    name=${selection#* }
    archive=$download/$name
    fetch_release_file "$base/$name" -o "$archive"
else
    archive=$1
    checksum=$2
fi
destination=${3:-"${CONNIE_HOME:-$HOME/.connie}/bin"}
# Authenticate the compressed archive before trusting any member or path.
if ! node -e 'const fs=require("fs"), crypto=require("crypto"), [p,h]=process.argv.slice(1); process.exit(/^[a-f0-9]{64}$/.test(h) && crypto.createHash("sha256").update(fs.readFileSync(p)).digest("hex")===h ? 0 : 3)' -- "$archive" "$checksum" >/dev/null 2>&1; then
    printf 'Release archive SHA256 mismatch or unreadable archive.\n' >&2
    exit 3
fi
mkdir -p "$destination"
destination=$(CDPATH='' cd -- "$destination" && pwd -P)
stage=$(mktemp -d "$destination/.connie-install-XXXXXX")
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
if "$remote" && [ "$name" != "connie-$version-$os-$arch.tar.gz" ]; then
    printf 'Release metadata version does not match the asset name.\n' >&2
    exit 3
fi
target="$destination/$version"
if [ ! -e "$target" ] && [ ! -L "$target" ] &&
    node -e 'require("fs").renameSync(process.argv[1], process.argv[2])' -- "$stage" "$target" >/dev/null 2>&1; then
    stage=
elif [ -e "$target" ] || [ -L "$target" ]; then
    # Windows may need to finish its launcher and PATH setup after WSL installed the runtime.
    if "$remote" || [ "${CONNIE_RESUME_WSL_INSTALL:-}" != 1 ] ||
        [ -L "$target" ] || [ ! -d "$target" ] || [ ! -x "$target/connie" ] ||
        ! cmp -s "$stage/SHA256SUMS" "$target/SHA256SUMS" ||
        ! node "$stage/release-manifest.mjs" verify "$target" >/dev/null 2>&1; then
        printf 'This version is already installed. Choose another installation root.\n' >&2
        exit 4
    fi
else
    printf 'Cannot install this version in the requested directory. Check permissions and concurrent installs.\n' >&2
    exit 4
fi
if "$remote"; then
    # Single-quote the installed path so the printed command can be pasted into sh.
    quoted=$(printf '%s' "$target" | sed "s/'/'\\\\''/g")
    printf "Installed Connie %s. Run:\n  export PATH='%s':\"\$PATH\"\n  connie up\n" "$version" "$quoted"
else
    printf '%s\n' "$target/connie"
fi

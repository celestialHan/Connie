#!/bin/sh
set -eu
umask 077
download=
stage=
lock=
trap 'if [ -n "$stage" ]; then rm -rf "$stage"; fi; if [ -n "$lock" ]; then rmdir "$lock"; fi; if [ -n "$download" ]; then rm -rf "$download"; fi' EXIT
trap 'exit 1' HUP INT TERM

fail() {
    printf '%s\n' "$2" >&2
    exit "$1"
}
sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum
    else
        shasum -a 256
    fi
}
case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail 3 'Unsupported OS.' ;;
esac
case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) fail 3 'Unsupported architecture.' ;;
esac

name=
case $# in
    0)
        release=${CONNIE_VERSION:-latest}
        case "$release" in
            latest) route=latest/download ;;
            [!a-zA-Z0-9_-]*|*[!a-zA-Z0-9._-]*) fail 2 'Invalid CONNIE_VERSION. Use a release tag or latest.' ;;
            *) route=download/$release ;;
        esac
        repo=${CONNIE_REPO:-celestialHan/Connie}
        base=${CONNIE_RELEASE_BASE_URL:-https://github.com/$repo/releases/$route}
        base=${base%/}
        protocol=https
        case "$base" in
            https://*) ;;
            *)
                if [ "${CONNIE_ALLOW_INSECURE_LOOPBACK:-}" != 1 ] ||
                    ! printf '%s\n' "$base" | LC_ALL=C awk '
                        NR != 1 || $0 !~ /^http:\/\/(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(\/[^[:space:]\\?#]*)?$/ { bad=1 }
                        END { exit (bad || NR != 1) }'; then
                    fail 2 'CONNIE_RELEASE_BASE_URL must use HTTPS. Only explicitly enabled loopback HTTP is allowed for tests.'
                fi
                protocol=http ;;
        esac
        fetch() {
            if [ "$protocol" = http ]; then
                set -- --noproxy '*' "$@"
            fi
            curl -q -fsSL --globoff --connect-timeout 15 --max-time 300 \
                --proto "=$protocol,https" --proto-redir '=https' "$@"
        }
        download=$(mktemp -d "${TMPDIR:-/tmp}/connie-download-XXXXXX")
        fetch "$base/SHA256SUMS.txt" -o "$download/SHA256SUMS.txt"
        selection=$(LC_ALL=C awk -v release="$release" -v suffix="-$os-$arch.tar.gz" '
            { sub(/\r$/, "") }
            /^[0-9a-f]+  connie-[a-zA-Z0-9_-][a-zA-Z0-9._-]*$/ && length($1)==64 &&
              substr($2, length($2)-length(suffix)+1)==suffix &&
              (release=="latest" || $2=="connie-" release suffix) { count++; entry=$1 " " $2 }
            END { if (count!=1) exit 3; print entry }
        ' "$download/SHA256SUMS.txt") || fail 3 "SHA256SUMS.txt must contain one checksum for $os/$arch ($release)."
        checksum=${selection%% *}
        name=${selection#* }
        archive=$download/$name
        fetch "$base/$name" -o "$archive"
        ;;
    2|3) archive=$1; checksum=$2 ;;
    *) fail 2 'Usage: install.sh [ARCHIVE EXPECTED_SHA256 [INSTALL_ROOT]]' ;;
esac

destination=${3:-"${CONNIE_HOME:-$HOME/.connie}/bin"}
actual=$(sha256 < "$archive") || fail 3 'Release archive SHA256 mismatch or unreadable archive.'
if [ "${#checksum}" -ne 64 ] || [ "${actual%% *}" != "$checksum" ]; then
    fail 3 'Release archive SHA256 mismatch or unreadable archive.'
fi
mkdir -p "$destination"
destination=$(CDPATH='' cd -- "$destination" && pwd -P)
stage=$(mktemp -d "$destination/.connie-install-XXXXXX")
members=$(tar -tzf "$archive")
expected=$(printf '%s\n' connie release.json SHA256SUMS)
[ "$members" = "$expected" ] || fail 3 'Invalid release archive members.'
for file in connie release.json SHA256SUMS; do
    # Stream each authenticated member to a fixed regular file.
    tar -xOzf "$archive" "$file" > "$stage/$file"
done
(cd "$stage" && for file in connie release.json; do
    actual=$(sha256 < "$file") || exit 3
    printf '%s  %s\n' "${actual%% *}" "$file"
done) | cmp -s "$stage/SHA256SUMS" - || fail 3 'Invalid release file manifest.'
version=$(LC_ALL=C sed -n 's/^{"schema_version":1,"version":"\([a-zA-Z0-9_-][a-zA-Z0-9._-]*\)","target":"'"$os"'\/'"$arch"'"}$/\1/p' "$stage/release.json")
[ -n "$version" ] || fail 3 'Release is incompatible with this OS or architecture.'
printf '{"schema_version":1,"version":"%s","target":"%s/%s"}\n' "$version" "$os" "$arch" |
    cmp -s "$stage/release.json" - || fail 3 'Invalid release metadata.'
[ -z "$name" ] || [ "$name" = "connie-$version-$os-$arch.tar.gz" ] || fail 3 'Release metadata version does not match the asset name.'
chmod 755 "$stage/connie"
target=$destination/$version
mkdir "$target.lock" 2>/dev/null || fail 4 'Cannot lock this version for installation.'
lock=$target.lock
if [ -e "$target" ] || [ -L "$target" ]; then
    fail 4 'This version is already installed. Choose another installation root.'
fi
mv "$stage" "$target"
stage=
if [ -n "$name" ]; then
    quoted=$(printf '%s' "$target" | sed "s/'/'\\\\''/g")
    printf "Installed Connie %s. Run:\n  export PATH='%s':\"\$PATH\"\n  connie up\n" "$version" "$quoted"
else
    printf '%s\n' "$target/connie"
fi

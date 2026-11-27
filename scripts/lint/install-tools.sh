#!/bin/sh
set -eu

cd "$(dirname "$0")/../.."
download_dir=$(mktemp -d)
trap 'rm -rf "$download_dir"' 0
bin_dir="$RUNNER_TEMP/connie-lint-bin"
mkdir -p "$bin_dir"

# CI supplies a space-delimited list of tool names from the job matrix.
set -f
for tool in $LINT_TOOLS; do
    asset=$(node -e '
        const { filename, url, sha256, binary } =
            require("./.github/lint/tools.lock.json")[process.argv[1]]["linux-amd64"];
        console.log(filename, url, sha256, binary ?? "-");
    ' "$tool")
    set -- $asset
    filename=$1
    url=$2
    checksum=$3
    binary=$4
    archive="$download_dir/$filename"
    curl --proto "=https" --proto-redir "=https" --fail --silent --show-error --location --retry 3 --output "$archive" "$url"
    printf '%s  %s\n' "$checksum" "$archive" | sha256sum -c -
    if [ "$binary" = - ]; then
        install -m 0755 "$archive" "$bin_dir/$tool"
    else
        # Archives can place the executable in a versioned subdirectory.
        members=$(tar -tzf "$archive")
        member=$(printf '%s\n' "$members" | awk -F/ -v binary="$binary" '
            $NF == binary { path = $0; matches++ }
            END { if (matches == 1) print path; else exit 1 }
        ') || {
            printf 'Expected one %s executable in %s.\n' "$binary" "$filename" >&2
            exit 1
        }
        tar -xOzf "$archive" -- "$member" >"$bin_dir/$tool"
        test -s "$bin_dir/$tool"
        chmod 0755 "$bin_dir/$tool"
    fi
done
printf '%s\n' "$bin_dir" >>"$GITHUB_PATH"

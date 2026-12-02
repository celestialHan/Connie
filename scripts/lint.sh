#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
config="$PWD/.github/lint"
export GOTOOLCHAIN=local GOPROXY=off
export GOCACHE="${GOCACHE:-$PWD/.gocache}"
export GOLANGCI_LINT_CACHE="${GOLANGCI_LINT_CACHE:-$PWD/.gocache/golangci}"

require_tool() {
    tool=$1
    command -v "$tool" >/dev/null 2>&1 || {
        printf 'Missing %s. Install the version in %s/tools.lock.json and add it to PATH.\n' "$tool" "$config" >&2
        exit 1
    }
    expected=$(node -p 'require(process.argv[1])[process.argv[2]].version' "$config/tools.lock.json" "$tool")
    output=$("$tool" --version)
    actual=$(printf '%s\n' "$output" | awk 'NR == 1 {
        for (i = 1; i <= NF; i++)
            if ($i ~ /^[0-9]+\.[0-9]+\.[0-9]+/) { print $i; exit }
    }')
    if [ "$actual" != "$expected" ]; then
        printf '%s version mismatch: expected %s, found %s.\n' "$tool" "$expected" "${actual:-unknown}" >&2
        exit 1
    fi
}

check_links() {
    require_tool lychee
    lychee --config "$config/lychee.toml" --root-dir "$PWD" "$@" .
}

scan_secrets() {
    gitleaks "$@" --config "$config/gitleaks.toml" \
        --gitleaks-ignore-path "$config/gitleaks.ignore" --redact=100 --no-banner .
}

run_check() {
    printf '\n== %s ==\n' "$1"
    case "$1" in
        structure)
            go -C scripts/lint test -mod=readonly ./...
            go -C scripts/lint run -mod=readonly . ../..
            ;;
        go)
            require_tool golangci-lint
            golangci-lint run --config "$config/golangci.yml" ./...
            (cd scripts/lint && golangci-lint run --config "$config/golangci.yml" ./...)
            ;;
        web)
            require_tool biome
            biome check --config-path "$config/biome.json" --diagnostic-level=error \
                .
            ;;
        docs-contracts)
            check_links --offline
            find contracts -type f -name '*.schema.json' -exec node -e '
                const fs = require("node:fs");
                for (const path of process.argv.slice(1)) {
                    try { JSON.parse(fs.readFileSync(path, "utf8")); }
                    catch (error) {
                        console.error(`${path}: ${error.message}`);
                        process.exitCode = 1;
                    }
                }
            ' {} +
            # The contract suite imports tests/integration/canonical-hash.mjs.
            node --test tests/integration/contract-test.mjs
            go test -mod=readonly ./internal/server/handler -run 'Test(FrozenHashVectors|FrozenMessageShapes|StrictRawJSON|FixtureAuthorizationAndGate)$'
            ;;
        security-workflow)
            require_tool gitleaks
            require_tool actionlint
            result=0
            scan_secrets dir || result=1
            scan_secrets git --log-opts=--all || result=1
            actionlint .github/workflows/*.yml || result=1
            return "$result"
            ;;
        external-links)
            check_links
            ;;
        *)
            printf 'Usage: %s [all|structure|go|web|docs-contracts|security-workflow|external-links]\n' "$0" >&2
            return 2
            ;;
    esac
}

if [ "$#" -gt 1 ]; then
    run_check invalid
elif [ "${1:-all}" = all ]; then
    for check in structure go web docs-contracts security-workflow; do
        run_check "$check"
    done
else
    run_check "$1"
fi

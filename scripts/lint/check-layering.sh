#!/bin/sh
set -eu

cd "$(dirname "$0")/../.."
config="$PWD/.github/lint"
tool_module="$PWD/scripts/lint/forbidcalls"
fixtures="$PWD/scripts/lint/testdata/layering"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' 0

architecture() {
    go-arch-lint check --output-color=false --arch-file "$config/server-architecture.yml"
}

imports() {
    golangci-lint run --config "$config/golangci.yml" --enable-only depguard ./internal/server/...
}

symbols() {
    "$scratch/forbidcalls" -config="$config/forbidcalls.yml" ./internal/server/handler/... ./internal/server/service/...
}

expect_failure() {
    diagnostic=$1
    shift
    if "$@" >"$scratch/diagnostics" 2>&1; then
        printf 'Expected %s to fail with %s\n' "$1" "$diagnostic" >&2
        exit 1
    fi
    cat "$scratch/diagnostics"
    if ! grep -E "$diagnostic" "$scratch/diagnostics" >/dev/null; then
        printf 'Missing expected diagnostic: %s\n' "$diagnostic" >&2
        exit 1
    fi
}

architecture
imports

mkdir "$scratch/project"
cp -R "$fixtures/." "$scratch/project/"
(
    cd "$scratch/project"
    # Populate otherwise unused components so the production config is checked unchanged.
    for directory in internal/cli internal/pkg/privatefs internal/pkg/process internal/pkg/slogx \
        internal/pkg/sqlitecheck internal/pkg/textnorm skills tests; do
        mkdir -p "$directory"
        printf 'package fixture\n' >"$directory/package.go"
    done

    go test -mod=readonly ./...
    architecture
    imports

    reverse=internal/server/service/reverse.go
    cp "$reverse.fixture" "$reverse"
    expect_failure "Component service shouldn't depend on connie/internal/server/handler in .*reverse\.go:" architecture
    rm "$reverse"

    outgoing=internal/server/dal/outgoing.go
    observer=internal/server/handler/observer_read.go
    mv "$observer" "$scratch/observer_read.go"
    cp "$outgoing.fixture" "$outgoing"
    expect_failure "Component dal shouldn't depend on connie/internal/local/fixture in .*outgoing\.go:" architecture
    for dependency in service handler handler/im/feishuim; do
        grep -E "Component dal shouldn't depend on connie/internal/server/$dependency in .*outgoing\.go:" "$scratch/diagnostics"
    done
    rm "$outgoing"
    mv "$scratch/observer_read.go" "$observer"

    for file in direct capture; do
        violation="internal/server/handler/$file.go"
        cp "$violation.fixture" "$violation"
        expect_failure "$file\.go:.*import .+ is not allowed.*\(depguard\)" imports
        rm "$violation"
    done
)

go -C "$tool_module" build -mod=readonly -o "$scratch/forbidcalls" github.com/t3spe/forbidcalls/cmd/forbidcalls
symbols
(
    cd "$scratch/project"
    symbols

    for file in direct capture; do
        violation="internal/server/handler/$file.go"
        cp "$violation.fixture" "$violation"
        reference=connie/internal/server/dal
        if [ "$file" = capture ]; then
            reference="$reference/mock"
        fi
        expect_failure "$file\.go:.*forbidden reference to $reference\.Read" symbols
        rm "$violation"
    done
)

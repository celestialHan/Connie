& {
    $ErrorActionPreference = 'Stop'
    if (-not (Get-Command wsl.exe -ErrorAction SilentlyContinue)) {
        throw 'Connie requires WSL 2. Run wsl --install and set a default Linux distribution.'
    }
    $installer = 'https://raw.githubusercontent.com/celestialHan/Connie/main/scripts/install.sh'
    # Forward release overrides as environment variables without shell interpolation.
    $variables = @('CONNIE_VERSION', 'CONNIE_REPO', 'CONNIE_RELEASE_BASE_URL', 'CONNIE_ALLOW_INSECURE_LOOPBACK')
    $previous = $env:WSLENV
    try {
        $env:WSLENV = (@($previous) + $variables | Where-Object { $_ }) -join ':'
        & wsl.exe --exec /bin/sh -c 'set -eu; installer=$(mktemp); trap ''rm -f "$installer"'' EXIT; curl -q -fsSL --proto "=https" --proto-redir "=https" "$1" -o "$installer"; /bin/sh "$installer"' connie-install $installer
        if ($LASTEXITCODE -ne 0) { throw 'Connie installation in WSL failed.' }
    } finally {
        $env:WSLENV = $previous
    }
}

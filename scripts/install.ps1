& {
    $ErrorActionPreference = 'Stop'
    $release = if ($env:CONNIE_VERSION) { $env:CONNIE_VERSION } else { 'latest' }
    if ($release -cnotmatch '\A[a-zA-Z0-9_-][a-zA-Z0-9._-]*\z') { throw 'Invalid CONNIE_VERSION. Use a release tag or latest.' }
    $repo = if ($env:CONNIE_REPO) { $env:CONNIE_REPO } else { 'celestialHan/Connie' }
    $route = if ($release -ceq 'latest') { 'latest/download' } else { "download/$release" }
    $base = if ($env:CONNIE_RELEASE_BASE_URL) { $env:CONNIE_RELEASE_BASE_URL.TrimEnd('/') } else { "https://github.com/$repo/releases/$route" }
    $loopback = $env:CONNIE_ALLOW_INSECURE_LOOPBACK -ceq '1' -and
        $base -cmatch '\Ahttp://(?:127\.0\.0\.1|localhost|\[::1\])(?::[0-9]+)?(?:/[^\s\\?#]*)?\z'
    if (-not ($base.StartsWith('https://', [StringComparison]::Ordinal) -or $loopback)) {
        throw 'CONNIE_RELEASE_BASE_URL must use HTTPS. Only explicitly enabled loopback HTTP is allowed for tests.'
    }

    if (-not (Get-Command wsl.exe -ErrorAction SilentlyContinue)) {
        throw 'Connie requires WSL 2. Run wsl --install and set a default Linux distribution.'
    }
    $nativeArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($nativeArch) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { throw "Unsupported Windows architecture: $nativeArch" }
    }
    $nodeArch = if ($arch -eq 'amd64') { 'x64' } else { 'arm64' }
    $nodePlatform = & wsl.exe --exec /bin/sh -lc 'node --input-type=module -e ''if (typeof import.meta.main !== `boolean`) process.exit(1); await import(`node:sqlite`); console.log(process.platform + `/` + process.arch)'''
    if ($LASTEXITCODE -ne 0 -or "$nodePlatform".Trim() -cne "linux/$nodeArch") {
        throw "Install Linux Node.js 24 ($arch) with node:sqlite and import.meta.main on the login shell PATH in your default WSL 2 distribution."
    }

    function Get-ReleaseFile([uri]$uri, [string]$path) {
        $deadline = [Threading.CancellationTokenSource]::new([TimeSpan]::FromSeconds(300))
        try {
            for ($redirects = 0; $redirects -le 10; $redirects++) {
                $response = $client.GetAsync($uri, [Net.Http.HttpCompletionOption]::ResponseHeadersRead, $deadline.Token).GetAwaiter().GetResult()
                try {
                    if ([int]$response.StatusCode -in @(301, 302, 303, 307, 308)) {
                        $location = $response.Headers.Location
                        if (-not $location) { throw 'Release download redirect is missing a destination.' }
                        $uri = [uri]::new($uri, $location)
                        if ($uri.Scheme -cne 'https') { throw 'Release download redirects must use HTTPS.' }
                        continue
                    }
                    $null = $response.EnsureSuccessStatusCode()
                    $body = $response.Content.ReadAsStreamAsync().GetAwaiter().GetResult()
                    $file = [IO.File]::Create($path)
                    try {
                        $body.CopyToAsync($file, 81920, $deadline.Token).GetAwaiter().GetResult()
                    } finally {
                        $file.Dispose()
                    }
                    return
                } finally {
                    $response.Dispose()
                }
            }
            throw 'Too many release download redirects.'
        } finally {
            $deadline.Dispose()
        }
    }

    Add-Type -AssemblyName System.Net.Http
    $handler = [Net.Http.HttpClientHandler]::new()
    $handler.AllowAutoRedirect = $false
    $handler.UseProxy = -not $loopback
    $client = [Net.Http.HttpClient]::new($handler)
    $client.Timeout = [TimeSpan]::FromSeconds(300)
    $temporary = Join-Path ([IO.Path]::GetTempPath()) ('connie-download-' + [guid]::NewGuid())
    try {
        New-Item -ItemType Directory -Path $temporary | Out-Null
        $sums = Join-Path $temporary 'SHA256SUMS.txt'
        Get-ReleaseFile "$base/SHA256SUMS.txt" $sums
        $suffix = "-windows-$arch.zip"
        $entries = @(foreach ($line in Get-Content -LiteralPath $sums) {
            if ($line -cmatch '\A([a-f0-9]{64})  (connie-([a-zA-Z0-9_-][a-zA-Z0-9._-]*)-windows-(amd64|arm64)\.zip)\z') {
                $name = $Matches[2]
                if ($name.EndsWith($suffix, [StringComparison]::Ordinal) -and ($release -ceq 'latest' -or $name -ceq "connie-$release$suffix")) {
                    @{ Hash = $Matches[1]; Name = $name; Version = $Matches[3] }
                }
            }
        })
        if ($entries.Count -ne 1) { throw "SHA256SUMS.txt must contain one checksum for windows/$arch ($release)." }
        $entry = $entries[0]
        $archive = Join-Path $temporary $entry.Name
        Get-ReleaseFile "$base/$($entry.Name)" $archive
        if ((Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant() -cne $entry.Hash) {
            throw 'Release archive SHA256 mismatch.'
        }
        $bundle = Join-Path $temporary 'bundle'
        Expand-Archive -LiteralPath $archive -DestinationPath $bundle
        $bin = Join-Path $env:LOCALAPPDATA "Connie\bin\$($entry.Version)"
        $innerHash = (Get-Content -LiteralPath (Join-Path $bundle 'connie-wsl.tar.gz.sha256') -TotalCount 1).Split(' ')[0]
        $utf8 = [Text.UTF8Encoding]::new($false)
        $previousEncoding = [Console]::OutputEncoding
        try {
            [Console]::OutputEncoding = $utf8
            $linuxBundle = & wsl.exe --exec wslpath -u ($bundle.Replace('\', '/'))
            if ($LASTEXITCODE -ne 0 -or -not $linuxBundle) { throw 'WSL could not access the downloaded bundle.' }
            $linuxBundle = "$linuxBundle".Trim()
            $linuxEntry = & wsl.exe --exec /usr/bin/env CONNIE_RESUME_WSL_INSTALL=1 /bin/sh -l "$linuxBundle/install.sh" "$linuxBundle/connie-wsl.tar.gz" $innerHash
            $linuxExit = $LASTEXITCODE
        } finally {
            [Console]::OutputEncoding = $previousEncoding
        }
        if ($linuxExit -ne 0 -or "$linuxEntry".Trim() -notmatch '\A/[^"\r\n%!]*\/connie\z') {
            throw 'Connie installation in WSL failed or returned an incompatible launcher path.'
        }
        $launcher = Get-Content -LiteralPath (Join-Path $bundle 'connie.cmd') -Raw
        New-Item -ItemType Directory -Path $bin -Force | Out-Null
        [IO.File]::WriteAllText((Join-Path $bin 'connie.cmd'), $launcher.Replace('@CONNIE_LINUX_ENTRY@', "$linuxEntry".Trim()), $utf8)
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        $remainingPath = @($userPath -split ';' | Where-Object { $_ -and $_ -ne $bin })
        [Environment]::SetEnvironmentVariable('Path', ((@($bin) + $remainingPath) -join ';'), 'User')
        $remainingProcessPath = @($env:Path -split ';' | Where-Object { $_ -and $_ -ne $bin })
        $env:Path = (@($bin) + $remainingProcessPath) -join ';'
        Write-Host "Installed Connie $($entry.Version). Run connie up. Open a new terminal if PATH has not refreshed."
    } finally {
        $client.Dispose()
        if (Test-Path -LiteralPath $temporary) {
            Remove-Item -LiteralPath $temporary -Recurse -Force
        }
    }
}

# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

param([Parameter(Mandatory = $true)][string]$Binary)

$ErrorActionPreference = 'Stop'
$bundleAsset = 'assistant-sandbox-core-windows-amd64.bundle'
$bundle = Join-Path (Split-Path -Parent (Resolve-Path -LiteralPath $Binary).Path) $bundleAsset
$bundleHash = $null
$assetName = 'assistant-sandbox-windows-amd64.exe'
if (Test-Path -LiteralPath $bundle -PathType Leaf) {
    $bundleHash = (Get-FileHash -LiteralPath $bundle -Algorithm SHA256).Hash.ToLowerInvariant()
    $assetName = 'assistant-sandbox-cli-windows-amd64.exe'
}
$binaryHash = (Get-FileHash -LiteralPath $Binary -Algorithm SHA256).Hash
$installer = Join-Path $PSScriptRoot '../../internal/installer/install-windows.ps1'
$originalLocalAppData = $env:LOCALAPPDATA
$originalProcessPath = $env:PATH
$originalUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$expectedVersion = & $Binary --version
if ($LASTEXITCODE -ne 0) { throw 'Could not read the fixture version.' }

$fixture = Join-Path ([IO.Path]::GetTempPath()) ([guid]::NewGuid().ToString('N'))
try {
    $assetDir = Join-Path $fixture 'assets'
    New-Item -ItemType Directory -Path $assetDir -Force | Out-Null
    Copy-Item -LiteralPath $Binary -Destination (Join-Path $assetDir $assetName)
    $checksums = Join-Path $assetDir 'SHA256SUMS'
    Set-Content -LiteralPath $checksums -Value "$binaryHash  $assetName" -Encoding Ascii
    if ($bundleHash) {
        Add-Content -LiteralPath $checksums -Value "$bundleHash  $bundleAsset" -Encoding Ascii
    }
    $env:LOCALAPPDATA = $fixture
    $installed = Join-Path $fixture 'Programs\AssistantSandbox\assistant-sandbox.exe'

    & ([scriptblock]::Create((Get-Content -Raw -LiteralPath $installer))) -AssetDirectory $assetDir
    if ((Get-Command assistant-sandbox.exe).Source -ne $installed) { throw 'Installed executable was not found on PATH.' }
    if ((& $installed --version) -ne $expectedVersion) { throw 'Unexpected installed version.' }
    $bundleCache = Join-Path (Split-Path -Parent $installed) '.assistant-sandbox-bundles'
    if (Test-Path -LiteralPath $bundleCache) { throw 'The installer created a guest bundle cache.' }

    Move-Item -LiteralPath $installed -Destination "$installed.previous"
    Set-Content -LiteralPath $installed -Value 'previous version' -Encoding Ascii
    & $installer -AssetDirectory $assetDir
    if ((Get-FileHash -LiteralPath $installed).Hash -ne $binaryHash) { throw 'Upgrade did not replace the old executable.' }
    if ((& $installed --version) -ne $expectedVersion) { throw 'Unexpected version after upgrade.' }

    if ($env:OS -eq 'Windows_NT' -and [IO.Path]::PathSeparator -eq ';') {
        $modified = "$installed.modified"
        Copy-Item -LiteralPath $installed -Destination $modified
        [IO.File]::AppendAllText($modified, 'previous fixture')
        Move-Item -LiteralPath $installed -Destination "$installed.before-self-update"
        Move-Item -LiteralPath $modified -Destination $installed
        $marker = Join-Path (Split-Path -Parent $installed) '.assistant-sandbox-install'
        $previousWrite = [DateTime]::UtcNow.AddDays(-1)
        [IO.File]::SetLastWriteTimeUtc($marker, $previousWrite)
        & $installed self update --asset-dir $assetDir
        if ($LASTEXITCODE -ne 0) { throw 'The executable failed to start self update.' }
        $deadline = [DateTime]::UtcNow.AddMinutes(1)
        do {
            Start-Sleep -Milliseconds 500
            $updated = [IO.File]::GetLastWriteTimeUtc($marker) -gt $previousWrite.AddMinutes(1)
        } until ($updated -or [DateTime]::UtcNow -gt $deadline)
        if (-not $updated -or (Get-FileHash -LiteralPath $installed).Hash -ne $binaryHash) {
            throw 'Native self update did not replace the executable.'
        }
    }

    if (Test-Path -LiteralPath $bundleCache) { throw 'The upgrade created a guest bundle cache.' }
    if ($bundleHash) {
        $previousBundle = $env:ASSISTANT_SANDBOX_BUNDLE
        try {
            $env:ASSISTANT_SANDBOX_BUNDLE = $bundle
            & $installed doctor --memory 768m
            if ($LASTEXITCODE -ne 0) { throw 'Installed CLI could not start with an offline bundle.' }
        } finally {
            $env:ASSISTANT_SANDBOX_BUNDLE = $previousBundle
        }
    }

    $badAssets = Join-Path $fixture 'invalid-assets'
    New-Item -ItemType Directory -Path $badAssets | Out-Null
    Set-Content -LiteralPath (Join-Path $badAssets 'SHA256SUMS') -Value "$('0' * 64)  $assetName" -Encoding Ascii
    if ($bundleHash) { Add-Content -LiteralPath (Join-Path $badAssets 'SHA256SUMS') -Value "$bundleHash  $bundleAsset" -Encoding Ascii }
    Set-Content -LiteralPath (Join-Path $badAssets $assetName) -Value 'invalid download' -Encoding Ascii
    try {
        & $installer -AssetDirectory $badAssets
        throw 'Expected the installer to reject an incorrect SHA-256.'
    } catch {
        if ($_.Exception.Message -notlike 'SHA-256 verification failed*') { throw }
    }
    if ((Get-FileHash -LiteralPath $installed).Hash -ne $binaryHash) { throw 'Failed upgrade modified the installed executable.' }
} finally {
    [Environment]::SetEnvironmentVariable('Path', $originalUserPath, 'User')
    $env:PATH = $originalProcessPath
    $env:LOCALAPPDATA = $originalLocalAppData
    Remove-Item -LiteralPath $fixture -Recurse -Force -ErrorAction SilentlyContinue
}

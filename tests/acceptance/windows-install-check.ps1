# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

param([Parameter(Mandatory = $true)][string]$Binary)

$ErrorActionPreference = 'Stop'
$assetName = 'assistant-sandbox-windows-amd64.exe'
$binaryHash = (Get-FileHash -LiteralPath $Binary -Algorithm SHA256).Hash
$installer = Join-Path $PSScriptRoot '../../tools/install-windows.ps1'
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
    Set-Content -LiteralPath (Join-Path $assetDir 'SHA256SUMS') -Value "$binaryHash  $assetName" -Encoding Ascii
    $env:LOCALAPPDATA = $fixture
    $installed = Join-Path $fixture 'Programs\AssistantSandbox\assistant-sandbox.exe'

    & $installer -AssetDirectory $assetDir
    if ((Get-Command assistant-sandbox.exe).Source -ne $installed) { throw 'Installed executable was not found on PATH.' }
    if ((& $installed --version) -ne $expectedVersion) { throw 'Unexpected installed version.' }

    Move-Item -LiteralPath $installed -Destination "$installed.previous"
    Set-Content -LiteralPath $installed -Value 'previous version' -Encoding Ascii
    & $installer -AssetDirectory $assetDir
    if ((Get-FileHash -LiteralPath $installed).Hash -ne $binaryHash) { throw 'Upgrade did not replace the old executable.' }
    if ((& $installed --version) -ne $expectedVersion) { throw 'Unexpected version after upgrade.' }

    $badAssets = Join-Path $fixture 'invalid-assets'
    New-Item -ItemType Directory -Path $badAssets | Out-Null
    Set-Content -LiteralPath (Join-Path $badAssets 'SHA256SUMS') -Value "$('0' * 64)  $assetName" -Encoding Ascii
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

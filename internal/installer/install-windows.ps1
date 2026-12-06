# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0
#Requires -Version 5.1

[CmdletBinding(DefaultParameterSetName = 'Release')]
param(
    [Parameter(ParameterSetName = 'Release')]
    [string]$Version,

    [Parameter(Mandatory = $true, ParameterSetName = 'Local')]
    [string]$AssetDirectory
)

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$logFile = Join-Path ([IO.Path]::GetTempPath()) 'assistant-sandbox-install.log'
$stage = $null

function Write-InstallLog($Message) {
    $line = '{0:yyyy-MM-dd HH:mm:ss} [assistant-sandbox] {1}' -f (Get-Date), $Message
    Write-Host $line
    Add-Content -LiteralPath $logFile -Value $line -Encoding UTF8 -ErrorAction SilentlyContinue
}

function Receive-ReleaseAsset($Name, $Destination) {
    if ($AssetDirectory) {
        $source = Join-Path $AssetDirectory $Name
        Write-InstallLog "Copying $source"
        Copy-Item -LiteralPath $source -Destination $Destination
    } else {
        $source = "$releaseUrl/$Name"
        Write-InstallLog "Downloading $source"
        Invoke-WebRequest -UseBasicParsing -Uri $source -OutFile $Destination -TimeoutSec 900
    }
}

try {
    Write-InstallLog "Starting Windows installer. Log: $logFile"
    $architecture = $env:PROCESSOR_ARCHITEW6432
    if (-not $architecture) { $architecture = $env:PROCESSOR_ARCHITECTURE }
    if ($env:OS -ne 'Windows_NT' -or $architecture -ne 'AMD64') {
        throw 'The Assistant Sandbox installer requires Windows x64.'
    }

    $repository = 'Cosmic-Developers-Union/assistant-sandbox'
    $assetName = 'assistant-sandbox-windows-amd64.exe'
    $releaseUrl = "https://github.com/$repository/releases/latest/download"
    if ($Version) {
        $tag = [Uri]::EscapeDataString($Version)
        $releaseUrl = "https://github.com/$repository/releases/download/$tag"
    }
    $installDir = $env:ASSISTANT_SANDBOX_INSTALL_DIR
    if (-not $installDir) { $installDir = Join-Path $env:LOCALAPPDATA 'Programs\AssistantSandbox' }
    $installDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($installDir)
    $destination = Join-Path $installDir 'assistant-sandbox.exe'
    Write-InstallLog "Install directory: $installDir"
    New-Item -ItemType Directory -Path $installDir -Force | Out-Null
    $stage = Join-Path $installDir ([guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $stage | Out-Null

    $checksums = Join-Path $stage 'SHA256SUMS'
    Receive-ReleaseAsset 'SHA256SUMS' $checksums
    $pattern = '^([0-9a-fA-F]{64})\s+\*?' + [regex]::Escape($assetName) + '\s*$'
    $entries = @(Select-String -LiteralPath $checksums -Pattern $pattern)
    if ($entries.Count -ne 1) { throw "SHA256SUMS must have one entry for $assetName." }
    $expected = $entries[0].Matches[0].Groups[1].Value

    if ((Test-Path -LiteralPath $destination -PathType Leaf) -and
        (Get-FileHash -LiteralPath $destination -Algorithm SHA256).Hash -eq $expected) {
        Write-InstallLog 'The selected version is already installed.'
    } else {
        $download = Join-Path $stage $assetName
        Receive-ReleaseAsset $assetName $download
        Write-InstallLog "Verifying SHA-256 for $assetName"
        if ((Get-FileHash -LiteralPath $download -Algorithm SHA256).Hash -ne $expected) {
            throw "SHA-256 verification failed for $assetName. Retry with files from the same release."
        }
        if (Test-Path -LiteralPath $destination -PathType Leaf) {
            try {
                [IO.File]::Replace($download, $destination, [NullString]::Value)
            } catch {
                throw "Could not replace $destination. Close running Assistant Sandbox sessions and retry. $($_.Exception.Message)"
            }
        } else {
            [IO.File]::Move($download, $destination)
        }
    }

    Set-Content -LiteralPath (Join-Path $installDir '.assistant-sandbox-install') -Encoding Ascii -Value 'assistant-sandbox standalone v1'
    if ($env:ASSISTANT_SANDBOX_NO_MODIFY_PATH -ne '1') {
        Write-InstallLog 'Checking the current user PATH'
        $pathSeparator = [IO.Path]::PathSeparator
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        if ($installDir -notin ($userPath -split $pathSeparator)) {
            $newPath = (($userPath, $installDir | Where-Object { $_ }) -join $pathSeparator)
            [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
        }
        if ($installDir -notin ($env:PATH -split $pathSeparator)) {
            $env:PATH = "$installDir$pathSeparator$env:PATH"
        }
    }

    & $destination --version
    if ($LASTEXITCODE -ne 0) { throw "Installed executable returned $LASTEXITCODE." }
    Write-InstallLog "Installed at $destination"
} catch {
    Write-InstallLog "Installation failed: $($_.Exception.Message)"
    throw
} finally {
    if ($stage) { Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue }
}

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
$logFile = Join-Path ([IO.Path]::GetTempPath()) 'assistant-sandbox-install.log'
$stage = $null

function Write-InstallLog($Message) {
    $line = '{0:yyyy-MM-dd HH:mm:ss} [assistant-sandbox] {1}' -f (Get-Date), $Message
    Write-Host $line
    Add-Content -LiteralPath $logFile -Value $line -Encoding UTF8 -ErrorAction SilentlyContinue
}

function Save-ReleaseDownload($Source, $Destination, $Name) {
    Add-Type -AssemblyName System.Net.Http
    $ProgressPreference = 'Continue'
    $client = [Net.Http.HttpClient]::new()
    $client.Timeout = [Threading.Timeout]::InfiniteTimeSpan
    $deadline = [Threading.CancellationTokenSource]::new([TimeSpan]::FromMinutes(15))
    $response = $inputStream = $outputStream = $null
    $activity = "Downloading $Name"
    $clock = [Diagnostics.Stopwatch]::StartNew()
    try {
        Write-Progress -Activity $activity -Status 'Connecting to GitHub...'
        $request = $client.GetAsync($Source, [Net.Http.HttpCompletionOption]::ResponseHeadersRead, $deadline.Token)
        while (-not $request.Wait(5000, $deadline.Token)) {
            Write-InstallLog "$activity - waiting for GitHub to respond ($([int]$clock.Elapsed.TotalSeconds)s)"
        }
        $response = $request.GetAwaiter().GetResult()
        $null = $response.EnsureSuccessStatusCode()
        $total = $response.Content.Headers.ContentLength
        $inputStream = $response.Content.ReadAsStreamAsync().GetAwaiter().GetResult()
        $outputStream = [IO.File]::Open($Destination, [IO.FileMode]::CreateNew)
        $buffer = [byte[]]::new(256KB)
        $clock.Restart()
        $received = $lastBytes = 0L
        $lastUpdate = $lastLog = 0.0
        $count = -1
        while ($count -ne 0) {
            $read = $inputStream.ReadAsync($buffer, 0, $buffer.Length, $deadline.Token)
            do {
                $finished = $read.Wait(1000, $deadline.Token)
                if ($finished) {
                    $count = $read.GetAwaiter().GetResult()
                    if ($count -gt 0) {
                        $outputStream.Write($buffer, 0, $count)
                        $received += $count
                    }
                }
                $now = $clock.Elapsed.TotalSeconds
                if ($now - $lastUpdate -ge 1) {
                    $rate = ($received - $lastBytes) / ($now - $lastUpdate) / 1MB
                    $percent = -1
                    $size = '{0:N1} MiB' -f ($received / 1MB)
                    if ($total -gt 0) {
                        $percent = [int][Math]::Floor([Math]::Min(100.0, 100.0 * $received / $total))
                        $size = '{0} / {1:N1} MiB ({2}%)' -f $size, ($total / 1MB), $percent
                    }
                    $status = '{0} at {1:N2} MiB/s' -f $size, $rate
                    if ($received -eq $lastBytes) { $status += ' (waiting for data)' }
                    Write-Progress -Activity $activity -Status $status -PercentComplete $percent
                    if ($now - $lastLog -ge 5) {
                        Write-InstallLog "$activity - $status"
                        $lastLog = $now
                    }
                    $lastUpdate = $now
                    $lastBytes = $received
                }
            } until ($finished)
        }
        if ($null -ne $total -and $received -ne $total) {
            throw "Incomplete download of $Name ($received of $total bytes)"
        }
        Write-InstallLog ('Downloaded {0} ({1:N1} MiB in {2:N1}s)' -f $Name, ($received / 1MB), $clock.Elapsed.TotalSeconds)
    } catch {
        if ($deadline.IsCancellationRequested) { throw "Download of $Name timed out after 15 minutes. Retry the installer." }
        throw "Download of $Name failed: $($_.Exception.GetBaseException().Message)"
    } finally {
        Write-Progress -Activity $activity -Completed
        if ($outputStream) { $outputStream.Dispose() }
        if ($inputStream) { $inputStream.Dispose() }
        if ($response) { $response.Dispose() }
        $client.Dispose()
        $deadline.Dispose()
    }
}

function Receive-ReleaseAsset($Name, $Destination) {
    if ($AssetDirectory) {
        $source = Join-Path $AssetDirectory $Name
        Write-InstallLog "Copying $source"
        Copy-Item -LiteralPath $source -Destination $Destination
    } else {
        $source = "$releaseUrl/$Name"
        Write-InstallLog "Downloading $source"
        Save-ReleaseDownload $source $Destination $Name
    }
}

function Get-ReleaseChecksum($Name, [switch]$Optional) {
    $pattern = '^([0-9a-fA-F]{64})\s+\*?' + [regex]::Escape($Name) + '\s*$'
    $entries = @(Select-String -LiteralPath $checksums -Pattern $pattern)
    if ($Optional -and $entries.Count -eq 0) { return }
    if ($entries.Count -ne 1) { throw "SHA256SUMS must have one entry for $Name." }
    return $entries[0].Matches[0].Groups[1].Value.ToLowerInvariant()
}

function Move-VerifiedReleaseAsset($Source, $Destination) {
    if (Test-Path -LiteralPath $Destination -PathType Leaf) {
        [IO.File]::Replace($Source, $Destination, [NullString]::Value)
    } else {
        [IO.File]::Move($Source, $Destination)
    }
}

try {
    Write-InstallLog "Starting Windows installer. Log: $logFile"
    $architecture = $env:PROCESSOR_ARCHITEW6432
    if (-not $architecture) { $architecture = $env:PROCESSOR_ARCHITECTURE }
    if ($env:OS -ne 'Windows_NT' -or $architecture -ne 'AMD64') {
        throw 'The Assistant Sandbox installer requires Windows x64.'
    }

    $installDir = $env:ASSISTANT_SANDBOX_INSTALL_DIR
    if (-not $installDir) { $installDir = Join-Path $env:LOCALAPPDATA 'Programs\AssistantSandbox' }
    $installDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($installDir)
    $originFile = Join-Path $installDir '.assistant-sandbox-release-repository'
    $repository = $env:ASSISTANT_SANDBOX_RELEASE_REPOSITORY
    if (-not $repository -and (Test-Path -LiteralPath $originFile -PathType Leaf)) {
        $repository = (Get-Content -Raw -LiteralPath $originFile).Trim()
    }
    if (-not $repository) { $repository = 'Cosmic-Developers-Union/assistant-sandbox' }
    if ($repository -notmatch '^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$') { throw 'Expected a GitHub release repository as OWNER/REPO.' }
    $releaseUrl = "https://github.com/$repository/releases/latest/download"
    if ($Version) {
        $tag = [Uri]::EscapeDataString($Version)
        $releaseUrl = "https://github.com/$repository/releases/download/$tag"
    }
    $destination = Join-Path $installDir 'assistant-sandbox.exe'
    Write-InstallLog "Install directory: $installDir"
    New-Item -ItemType Directory -Path $installDir -Force | Out-Null
    $stage = Join-Path $installDir ([guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $stage | Out-Null

    $checksums = Join-Path $stage 'SHA256SUMS'
    Receive-ReleaseAsset 'SHA256SUMS' $checksums
    $assetName = 'assistant-sandbox-cli-windows-amd64.exe'
    $expected = Get-ReleaseChecksum $assetName -Optional
    if ($expected) {
        $bundleAsset = 'assistant-sandbox-core-windows-amd64.bundle'
        $bundleHash = Get-ReleaseChecksum $bundleAsset
        $bundleDir = Join-Path $installDir '.assistant-sandbox-bundles'
        New-Item -ItemType Directory -Path $bundleDir -Force | Out-Null
        $bundle = Join-Path $bundleDir "$bundleHash.bundle"
        if ((Test-Path -LiteralPath $bundle -PathType Leaf) -and
            (Get-FileHash -LiteralPath $bundle -Algorithm SHA256).Hash -eq $bundleHash) {
            Write-InstallLog 'Reusing the installed guest bundle.'
        } else {
            $stagedBundle = Join-Path $stage $bundleAsset
            Receive-ReleaseAsset $bundleAsset $stagedBundle
            Write-InstallLog "Verifying SHA-256 for $bundleAsset"
            if ((Get-FileHash -LiteralPath $stagedBundle -Algorithm SHA256).Hash -ne $bundleHash) {
                throw "SHA-256 verification failed for $bundleAsset. Retry with files from the same release."
            }
            Move-VerifiedReleaseAsset $stagedBundle $bundle
        }
    } else {
        $assetName = 'assistant-sandbox-windows-amd64.exe'
        $expected = Get-ReleaseChecksum $assetName
    }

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
        try {
            Move-VerifiedReleaseAsset $download $destination
        } catch {
            throw "Could not replace $destination. Close running Assistant Sandbox sessions and retry. $($_.Exception.Message)"
        }
    }

    Set-Content -LiteralPath (Join-Path $installDir '.assistant-sandbox-install') -Encoding Ascii -Value 'assistant-sandbox standalone v1'
    Set-Content -LiteralPath $originFile -Encoding Ascii -Value $repository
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

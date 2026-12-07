# SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

param([Parameter(Mandatory = $true)][string]$Binary)

$ErrorActionPreference = "Stop"
$workspace = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$python = (Get-Command python.exe).Source
$name = "asb" + [guid]::NewGuid().ToString("N").Substring(0, 10)
$password = ConvertTo-SecureString ([guid]::NewGuid().ToString("N") + "1!aZ") -AsPlainText -Force
$user = New-LocalUser -Name $name -Password $password
$stage = Join-Path $env:RUNNER_TEMP $name

try {
    $users = [System.Security.Principal.SecurityIdentifier]"S-1-5-32-545"
    if (-not (Get-LocalGroupMember -SID $users | Where-Object { $_.SID -eq $user.SID })) {
        Add-LocalGroupMember -SID $users -Member $user
    }
    New-Item -ItemType Directory -Path "$stage\sdk\python\src", "$stage\tests\acceptance", "$stage\scratch" -Force | Out-Null
    Copy-Item $Binary "$stage\assistant-sandbox.exe"
    $bundle = Join-Path (Split-Path -Parent (Resolve-Path -LiteralPath $Binary).Path) 'assistant-sandbox-core-windows-amd64.bundle'
    if (Test-Path -LiteralPath $bundle -PathType Leaf) { Copy-Item -LiteralPath $bundle -Destination $stage }
    $engine = Join-Path (Split-Path -Parent (Resolve-Path -LiteralPath $Binary).Path) 'assistant-sandbox-engine-qemu-windows-amd64.tar.gz'
    Copy-Item -LiteralPath $engine -Destination $stage
    Copy-Item "$workspace\sdk\python\src\assistant_sandbox" "$stage\sdk\python\src" -Recurse
    Copy-Item "$PSScriptRoot\platform-check.py", "$PSScriptRoot\host-check.py", "$PSScriptRoot\browser_preview.py" "$stage\tests\acceptance"
    $sid = "*" + $user.SID.Value
    & icacls $stage /grant "${sid}:(OI)(CI)RX" | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not grant access to the acceptance fixtures" }
    & icacls "$stage\scratch" /grant "${sid}:(OI)(CI)M" | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not grant access to the temporary workspace" }

    $credential = [PSCredential]::new("$env:COMPUTERNAME\$name", $password)
    $arguments = '"{0}\tests\acceptance\platform-check.py" "{0}\assistant-sandbox.exe" qemu --browser --standard-user' -f $stage
    $process = Start-Process -FilePath $python -ArgumentList $arguments -Credential $credential `
        -WorkingDirectory $stage -LoadUserProfile -Wait -PassThru `
        -Environment @{ TEMP = "$stage\scratch"; TMP = "$stage\scratch"; LOCALAPPDATA = "$stage\scratch" } `
        -RedirectStandardOutput "$stage\stdout.log" -RedirectStandardError "$stage\stderr.log"
    Get-Content "$stage\stdout.log", "$stage\stderr.log"
    if ($process.ExitCode -ne 0) { throw "Windows standard-user acceptance failed with code $($process.ExitCode)" }
} finally {
    Remove-LocalUser -Name $name
    Remove-Item $stage -Recurse -Force -ErrorAction SilentlyContinue
}

<#
.SYNOPSIS
Tests install.ps1 as a user runs it: irm <url>/install.ps1 | iex, without administrator rights.

.DESCRIPTION
The workflows ci and release run it on Windows (docs/releasing.md). For each shell of -Shells
that is on this machine (Windows PowerShell 5.1 and PowerShell 7), it checks that:
  - irm | iex, with the options in environment variables, puts knoll.exe in a temporary folder,
    and knoll.exe --version runs
  - a .zip whose SHA-256 does not match SHA256SUMS stops the install with "checksum mismatch",
    and installs nothing
  - the user PATH (KNOLL_INSTALL_NO_PATH=1), %ProgramFiles%\Knoll, %ProgramData%\Knoll and
    the service KnollRoot do not change
install.ps1 and the release files come from an HTTP server on 127.0.0.1 (python -m http.server).

-Archives DIR: install from the knoll_<v>_windows_<cpu>.zip in DIR (the release workflow: the
archives of the job cli). Default: the newest release on GitHub, without a token.
-NoGitHub: skip the install from GitHub (a private repository has no anonymous download); only the
tampered .zip and the no-admin checks run.
-Want VERSION: knoll.exe --version must print "knoll version v<VERSION>".
#>
param(
    [string]$Archives = "",
    [switch]$NoGitHub,
    [string]$Want = "",
    [string[]]$Shells = @("powershell", "pwsh")
)

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

function Fail([string]$msg) { throw "install-test.ps1: $msg" }

$installScript = (Resolve-Path (Join-Path $PSScriptRoot "install.ps1")).Path
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
$Want = $Want.TrimStart("v")
$work = Join-Path ([IO.Path]::GetTempPath()) ("knoll-install-test-" + [Guid]::NewGuid().ToString("N"))
$srv = Join-Path $work "srv"
$latest = Join-Path $srv "latest\download"
$tamperedDir = Join-Path $srv "download\v0.0.0-tampered"
New-Item -ItemType Directory -Force -Path $latest, $tamperedDir | Out-Null

function Get-Sha256([string]$path) { (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash.ToLower() }

function Get-Snapshot {
    $lines = foreach ($p in @("$env:ProgramFiles\Knoll", "$env:ProgramData\Knoll")) { "${p}: $(Test-Path -LiteralPath $p)" }
    if (Get-Command Get-Service -ErrorAction SilentlyContinue) {
        $lines += "service KnollRoot: $([bool](Get-Service -Name KnollRoot -ErrorAction SilentlyContinue))"
    }
    $lines += "user PATH: $([Environment]::GetEnvironmentVariable('Path', 'User'))"
    return ($lines -join "`n")
}
$before = Get-Snapshot

# The release files: install.ps1, latest/download/ with the .zip of this machine (-Archives), and
# download/v0.0.0-tampered/ with a .zip that does not match its SHA256SUMS.
Copy-Item -LiteralPath $installScript -Destination (Join-Path $srv "install.ps1")
$tampered = Join-Path $tamperedDir "knoll_0.0.0-tampered_windows_$arch.zip"
if ($Archives) {
    $real = Get-ChildItem -LiteralPath $Archives -Filter "knoll_*_windows_$arch.zip" | Select-Object -First 1
    if (-not $real) { Fail "$Archives has no knoll_*_windows_$arch.zip" }
    Copy-Item -LiteralPath $real.FullName -Destination $latest
    "$(Get-Sha256 $real.FullName)  $($real.Name)" | Set-Content -Encoding ascii -LiteralPath (Join-Path $latest "SHA256SUMS")
    Copy-Item -LiteralPath $real.FullName -Destination $tampered
} else {
    $fake = Join-Path $work "fake\knoll.exe"
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $fake) | Out-Null
    Set-Content -LiteralPath $fake -Value "not a program"
    Compress-Archive -LiteralPath $fake -DestinationPath $tampered
}
"$(Get-Sha256 $tampered)  $(Split-Path -Leaf $tampered)" | Set-Content -Encoding ascii -LiteralPath (Join-Path $tamperedDir "SHA256SUMS")
[IO.File]::AppendAllText($tampered, "tampered")

$python = $null
foreach ($c in @("python", "python3")) {
    $cmd = Get-Command $c -ErrorAction SilentlyContinue
    if ($cmd -and ((& $cmd.Source --version 2>&1 | Out-String) -match "Python 3")) { $python = $cmd.Source; break }
}
if (-not $python) { Fail "no python 3 for the HTTP server" }
$listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
$listener.Start()
$port = $listener.LocalEndpoint.Port
$listener.Stop()
$server = Start-Process -FilePath $python -ArgumentList "-m", "http.server", "$port", "--bind", "127.0.0.1", "--directory", "`"$srv`"" `
    -PassThru -NoNewWindow -RedirectStandardOutput (Join-Path $work "server.out") -RedirectStandardError (Join-Path $work "server.err")
$base = "http://127.0.0.1:$port"

# Install-Piped runs irm $base/install.ps1 | iex in a new $shell with the environment variables
# $vars. It returns the exit code and the output.
function Install-Piped([string]$shell, [hashtable]$vars) {
    $names = @("KNOLL_INSTALL_BIN_DIR", "KNOLL_INSTALL_VERSION", "KNOLL_INSTALL_NO_PATH", "KNOLL_RELEASE_BASE", "KNOLL_RELEASE_TOKEN")
    foreach ($n in $names) { [Environment]::SetEnvironmentVariable($n, $vars[$n], "Process") }
    $ErrorActionPreference = "Continue"
    $out = & $shell -NoProfile -ExecutionPolicy Bypass -Command "irm $base/install.ps1 | iex" 2>&1 | Out-String
    $code = $LASTEXITCODE
    foreach ($n in $names) { [Environment]::SetEnvironmentVariable($n, $null, "Process") }
    return @{ Code = $code; Out = $out }
}

try {
    $ready = $false
    for ($i = 0; $i -lt 50 -and -not $ready; $i++) {
        try { Invoke-WebRequest -Uri "$base/install.ps1" -UseBasicParsing | Out-Null; $ready = $true } catch { Start-Sleep -Milliseconds 200 }
    }
    if (-not $ready) { Fail "the HTTP server does not answer: $(Get-Content -Raw -LiteralPath (Join-Path $work 'server.err'))" }

    $ran = 0
    foreach ($shell in $Shells) {
        if (-not (Get-Command $shell -ErrorAction SilentlyContinue)) { Write-Host "skip: no $shell"; continue }
        $ran++
        $label = (& $shell -NoProfile -Command '"PowerShell $($PSVersionTable.PSVersion)"' | Out-String).Trim()

        # 1. irm | iex.
        if (-not $Archives -and $NoGitHub) {
            Write-Host "skip: ${label}: the install from GitHub (-NoGitHub)"
        } else {
            $bin = Join-Path $work "$shell\bin"
            $vars = @{ KNOLL_INSTALL_BIN_DIR = $bin; KNOLL_INSTALL_NO_PATH = "1" }
            $from = "the newest release on GitHub"
            if ($Archives) { $vars["KNOLL_RELEASE_BASE"] = $base; $from = "$($real.Name) on $base" }
            $start = Get-Date
            $r = Install-Piped $shell $vars
            Write-Host $r.Out
            if ($r.Code -ne 0) { Fail "${label}: the install of $from failed (exit $($r.Code))" }
            $exe = Join-Path $bin "knoll.exe"
            if (-not (Test-Path -LiteralPath $exe)) { Fail "${label}: no $exe after the install" }
            $got = (& $exe --version | Out-String).Trim()
            if ($Want -and $got -ne "knoll version v$Want") { Fail "${label}: knoll.exe --version prints $got, want knoll version v$Want" }
            Write-Host "ok: ${label}: irm | iex of $from put $got in $bin in $([int]((Get-Date) - $start).TotalSeconds) s"
        }

        # 2. A tampered .zip.
        $bin2 = Join-Path $work "$shell\bin2"
        $r = Install-Piped $shell @{ KNOLL_INSTALL_BIN_DIR = $bin2; KNOLL_INSTALL_NO_PATH = "1"; KNOLL_INSTALL_VERSION = "0.0.0-tampered"; KNOLL_RELEASE_BASE = $base }
        if ($r.Code -eq 0) { Fail "${label}: the install of a tampered .zip passed: $($r.Out)" }
        if ($r.Out -notmatch "checksum mismatch for $([regex]::Escape((Split-Path -Leaf $tampered)))") { Fail "${label}: the tampered .zip failed without a checksum message: $($r.Out)" }
        if (Test-Path -LiteralPath (Join-Path $bin2 "knoll.exe")) { Fail "${label}: the tampered .zip installed knoll.exe" }
        Write-Host "ok: ${label}: a tampered .zip stops the install with a checksum mismatch"
    }
    if ($ran -eq 0) { Fail "none of $($Shells -join ', ') is on this machine" }

    # 3. No administrator rights, no system path, no user PATH change.
    $after = Get-Snapshot
    if ($after -ne $before) { Fail "install.ps1 changed the system or the user PATH. Before:`n$before`nAfter:`n$after" }
    Write-Host "ok: no change in %ProgramFiles%\Knoll, %ProgramData%\Knoll, the service KnollRoot and the user PATH"
    # The tampered installs left exit code 1 in LASTEXITCODE: the runner step would take it as a failure.
    $global:LASTEXITCODE = 0
} finally {
    Stop-Process -Id $server.Id -Force -ErrorAction SilentlyContinue
    Start-Sleep -Milliseconds 300
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
}

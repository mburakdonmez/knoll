<#
.SYNOPSIS
Installs the knoll CLI on Windows for the current user.

.DESCRIPTION
Installs knoll.exe to %LOCALAPPDATA%\Knoll\bin (no administrator rights) and adds that
folder to the user PATH. The download is verified against the release SHA256SUMS file.

After the install, -Relay with -Pair links this machine to the team of a pairing code
(knoll link add), and -Service runs knoll serve at logon (a scheduled task of the user).
Each release has this file as an asset. A relay serves it at <relay>/install.ps1 and its
release files at <relay>/releases.

The script downloads from https://github.com/mburakdonmez/knoll/releases and needs no token.
When every release is a pre-release, it asks the GitHub API for the newest one.
It runs the same with -File, with & ([scriptblock]::Create(...)) and with irm | iex. A failure
throws an error, and nothing stays in the PowerShell session (no variable, no function).

Environment (with irm | iex, which takes no parameters):
  KNOLL_INSTALL_VERSION   the default of -Version
  KNOLL_INSTALL_BIN_DIR   the default of -BinDir
  KNOLL_INSTALL_NO_PATH   1: the same as -NoPath
  KNOLL_RELEASE_BASE      base URL of a release mirror (same as -Base). Files are read from
                           <base>/download/v<version>/ and <base>/latest/download/.
  KNOLL_RELEASE_TOKEN     optional GitHub token for the GitHub API (60 requests an hour for each
                           IP address without it). It is also sent to KNOLL_RELEASE_BASE.

.EXAMPLE
irm https://github.com/mburakdonmez/knoll/releases/latest/download/install.ps1 | iex
.EXAMPLE
$env:KNOLL_INSTALL_BIN_DIR = "C:\tools\knoll"; irm https://github.com/mburakdonmez/knoll/releases/latest/download/install.ps1 | iex
.EXAMPLE
powershell -ExecutionPolicy Bypass -File install.ps1
.EXAMPLE
powershell -ExecutionPolicy Bypass -File install.ps1 -FromFile .\knoll_0.3.0_windows_amd64.zip
.EXAMPLE
powershell -ExecutionPolicy Bypass -File install.ps1 -Uninstall
.EXAMPLE
& ([scriptblock]::Create((irm https://relay.example.org/install.ps1))) -Base https://relay.example.org/releases -Relay https://relay.example.org -Pair ABCD-EFGH -Service
#>
[CmdletBinding()]
param(
    [string]$Version = $env:KNOLL_INSTALL_VERSION,  # for example 0.3.0; default: the latest release, else the newest pre-release
    [string]$FromFile = "",     # a local release .zip or a knoll.exe
    [string]$Checksums = "",    # SHA256SUMS for -FromFile (default: SHA256SUMS next to it)
    [string]$BinDir = $env:KNOLL_INSTALL_BIN_DIR,   # default: %LOCALAPPDATA%\Knoll\bin
    [switch]$NoPath,            # do not change the user PATH
    [switch]$Force,             # replace a knoll.exe that the Knoll desktop app installed
    [switch]$Uninstall,
    [string]$Base = "",         # release files from this URL, for example https://relay.example.org/releases (same as KNOLL_RELEASE_BASE)
    [string]$Relay = "",        # the relay for -Pair
    [string]$Pair = "",         # link this machine to the team of the pairing code (knoll link add)
    [switch]$Service,           # run knoll serve at logon: a scheduled task of the user
    [switch]$SkipInstall,       # do not download: use the knoll.exe that is installed
    [switch]$DryRun             # show the steps, change nothing
)

# The body runs in a child scope: with irm | iex, no variable, function or preference stays in the
# session. A failure throws (exit would close the window of irm | iex).
& {
    $ErrorActionPreference = "Stop"
    $ProgressPreference = "SilentlyContinue"
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    function Fail([string]$msg) {
        throw "install.ps1: $msg"
    }

    $Releases = "https://github.com/mburakdonmez/knoll/releases"
    $Api = "https://api.github.com/repos/mburakdonmez/knoll"
    $ReleaseBase = if ($Base) { $Base.TrimEnd("/") } elseif ($env:KNOLL_RELEASE_BASE) { $env:KNOLL_RELEASE_BASE.TrimEnd("/") } else { "" }
    if ($env:KNOLL_INSTALL_NO_PATH -eq "1") { $NoPath = $true }
    $Relay = $Relay.TrimEnd("/")
    if ($Pair -and -not $Relay) { Fail "-Pair needs -Relay" }
    if ($Relay -and -not $Pair) { Fail "-Relay needs -Pair: copy both from the Add a node dialog of the relay" }
    if ($Relay -and -not ($Relay -like "https://*" -or $Relay -like "http://*")) { Fail "-Relay must be a full URL, for example https://relay.example.org" }

    if (-not $BinDir) {
        if (-not $env:LOCALAPPDATA) { Fail "LOCALAPPDATA is not set: use -BinDir" }
        $BinDir = Join-Path $env:LOCALAPPDATA "Knoll\bin"
    }
    $BinDir = [IO.Path]::GetFullPath($BinDir)
    $Target = Join-Path $BinDir "knoll.exe"
    $AppMarker = Join-Path $BinDir "knoll-desktop.json"   # written by the desktop app for its own copy

    function Get-UserPath {
        $p = [Environment]::GetEnvironmentVariable("Path", "User")
        if ($null -eq $p) { return "" }
        return $p
    }

    function Test-OnPath([string]$pathValue, [string]$dir) {
        foreach ($e in ($pathValue -split ";")) {
            if ($e -and ($e.TrimEnd("\") -ieq $dir.TrimEnd("\"))) { return $true }
        }
        return $false
    }

    function Check-Owner {
        if ((Test-Path -LiteralPath $AppMarker) -and -not $Force) {
            Fail "$Target belongs to the Knoll desktop app. Use -Force to replace it, or turn off 'Install CLI' in the app."
        }
    }

    if ($Uninstall) {
        if (-not (Test-Path -LiteralPath $Target)) {
            Write-Host "knoll is not installed in $BinDir."
        } else {
            Check-Owner
            Remove-Item -LiteralPath $Target -Force
            Remove-Item -LiteralPath (Join-Path $BinDir ".knoll.exe.previous") -Force -ErrorAction SilentlyContinue # an update keeps the version that it replaced
            Write-Host "Removed $Target. Your data in $env:USERPROFILE\.knoll is kept; delete that folder to remove it too."
        }
        if (-not $NoPath) {
            $userPath = Get-UserPath
            if (Test-OnPath $userPath $BinDir) {
                $kept = ($userPath -split ";" | Where-Object { $_ -and ($_.TrimEnd("\") -ine $BinDir.TrimEnd("\")) }) -join ";"
                [Environment]::SetEnvironmentVariable("Path", $kept, "User")
                Write-Host "Removed $BinDir from your user PATH."
            }
        }
        return
    }

    if (-not $SkipInstall) { Check-Owner }

    switch ($env:PROCESSOR_ARCHITECTURE) {
        "AMD64" { $arch = "amd64" }
        "ARM64" { $arch = "arm64" }
        default { Fail "unsupported CPU $($env:PROCESSOR_ARCHITECTURE): Knoll supports amd64 and arm64" }
    }
    if ($env:PROCESSOR_ARCHITEW6432 -eq "ARM64") { $arch = "arm64" }

    function Get-ExpectedSum([string]$sumsFile, [string]$name) {
        foreach ($line in Get-Content -LiteralPath $sumsFile) {
            $parts = $line -split "\s+", 2
            if ($parts.Count -eq 2 -and $parts[1].TrimStart("*") -eq $name) { return $parts[0].ToLower() }
        }
        return ""
    }

    function Confirm-Sum([string]$file, [string]$sumsFile, [string]$name) {
        $want = Get-ExpectedSum $sumsFile $name
        if (-not $want) { Fail "$name is not listed in the checksums file" }
        $got = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLower()
        if ($got -ne $want) { Fail "checksum mismatch for ${name}: expected $want, got $got" }
        Write-Host "Checksum OK ($name)."
    }

    # Get-Url downloads url. KNOLL_RELEASE_TOKEN goes only to the GitHub API and to the release
    # mirror, never to the release downloads of github.com.
    function Get-Url([string]$url, [string]$dest, [string]$accept = "*/*") {
        # Windows PowerShell does not send the Authorization header on a redirect to another host.
        $headers = @{ "Accept" = $accept }
        $toApi = $url.StartsWith("$Api/") -or ($ReleaseBase -and $url.StartsWith("$ReleaseBase/"))
        if ($env:KNOLL_RELEASE_TOKEN -and $toApi) { $headers["Authorization"] = "Bearer $($env:KNOLL_RELEASE_TOKEN)" }
        Invoke-WebRequest -Uri $url -OutFile $dest -Headers $headers -UseBasicParsing
    }

    # Get-NewestTag prints the tag of the newest v<version> release from the GitHub API, also a
    # pre-release. The images-<imgver> releases have no CLI.
    function Get-NewestTag([string]$work) {
        $file = Join-Path $work "releases.json"
        $hint = "Check the network. GitHub allows 60 API requests an hour without a token: to raise the limit, set KNOLL_RELEASE_TOKEN to a GitHub token."
        try { Get-Url "$Api/releases?per_page=30" $file "application/vnd.github+json" } catch { Fail "cannot read the releases from GitHub. $hint ($($_.Exception.Message))" }
        # Windows PowerShell 5.1 emits a JSON array as one object: the second pipeline enumerates it.
        $first = Get-Content -Raw -Encoding UTF8 -LiteralPath $file | ConvertFrom-Json | ForEach-Object { $_ } |
            Where-Object { $_.tag_name -match '^v[0-9]' } | Select-Object -First 1
        if (-not $first) { Fail "there is no Knoll release yet" }
        return $first.tag_name
    }

    # Get-ApiRelease reads the release from the GitHub API with KNOLL_RELEASE_TOKEN (a private fork,
    # or more API requests): the asked version, else the latest release, else the newest pre-release.
    function Get-ApiRelease([string]$work) {
        $file = Join-Path $work "release.json"
        $json = "application/vnd.github+json"
        if ($Version) {
            $tag = "v$($Version.TrimStart('v'))"
        } else {
            $tag = ""
            try { Get-Url "$Api/releases/latest" $file $json; $tag = (Get-Content -Raw -Encoding UTF8 -LiteralPath $file | ConvertFrom-Json).tag_name } catch {}
            if (-not $tag) { $tag = Get-NewestTag $work }
        }
        try { Get-Url "$Api/releases/tags/$tag" $file $json } catch { Fail "cannot read release $tag from GitHub. Check the network, the version and KNOLL_RELEASE_TOKEN. ($($_.Exception.Message))" }
        return (Get-Content -Raw -Encoding UTF8 -LiteralPath $file | ConvertFrom-Json)
    }

    # Save-ReleaseFile downloads the release file $file: from the API assets of $release when it is
    # set, else from $dir.
    function Save-ReleaseFile([string]$file, [string]$dest) {
        if ($release) {
            $asset = $release.assets | Where-Object { $_.name -eq $file } | Select-Object -First 1
            if (-not $asset) { Fail "release $($release.tag_name) has no file $file" }
            try { Get-Url $asset.url $dest "application/octet-stream" } catch { Fail "cannot download $file of $($release.tag_name): $($_.Exception.Message)" }
        } else {
            try { Get-Url "$dir/$file" $dest } catch { Fail "cannot download $dir/${file}: check the network and the version ($($_.Exception.Message))" }
        }
    }

    # Install-Binary downloads, checks and installs knoll.exe to $Target.
    function Install-Binary {
        $work = Join-Path ([IO.Path]::GetTempPath()) ("knoll-install-" + [Guid]::NewGuid().ToString("N"))
        New-Item -ItemType Directory -Path $work | Out-Null
        try {
            $archive = ""
            $exe = Join-Path $work "knoll.exe"
            if ($FromFile) {
                if (-not (Test-Path -LiteralPath $FromFile -PathType Leaf)) { Fail "no file $FromFile" }
                $FromFile = (Resolve-Path -LiteralPath $FromFile).Path
                $name = Split-Path -Leaf $FromFile
                if (-not $Checksums) { $Checksums = Join-Path (Split-Path -Parent $FromFile) "SHA256SUMS" }
                if ((Test-Path -LiteralPath $Checksums) -and (Get-ExpectedSum $Checksums $name)) {
                    Confirm-Sum $FromFile $Checksums $name
                } else {
                    Write-Host "Not verified: no checksum for $name (give -Checksums SHA256SUMS to verify)."
                }
                if ($name -like "*.zip") { $archive = $FromFile } else { Copy-Item -LiteralPath $FromFile -Destination $exe }
            } else {
                $sums = Join-Path $work "SHA256SUMS"
                $release = $null
                $base = if ($ReleaseBase) { $ReleaseBase } else { $Releases }
                if (-not $ReleaseBase -and $env:KNOLL_RELEASE_TOKEN) {
                    $release = Get-ApiRelease $work
                } elseif ($Version) {
                    $dir = "$base/download/v$($Version.TrimStart('v'))"
                } else {
                    $dir = "$base/latest/download"
                    if (-not $ReleaseBase) {
                        # GitHub's latest release skips pre-releases: with only pre-releases, take the newest one.
                        try { Get-Url "$dir/SHA256SUMS" $sums } catch { Remove-Item -LiteralPath $sums -ErrorAction SilentlyContinue; $dir = "$base/download/$(Get-NewestTag $work)" }
                    }
                }
                if (-not (Test-Path -LiteralPath $sums)) { Save-ReleaseFile "SHA256SUMS" $sums }
                $name = ""
                foreach ($line in Get-Content -LiteralPath $sums) {
                    $f = ($line -split "\s+", 2)[-1].TrimStart("*")
                    if ($f -like "knoll_*_windows_$arch.zip") { $name = $f; break }
                }
                if (-not $name) { Fail "the release has no knoll archive for windows/$arch" }
                Write-Host "Downloading $name..."
                $archive = Join-Path $work $name
                Save-ReleaseFile $name $archive
                Confirm-Sum $archive $sums $name
            }

            if ($archive) {
                $x = Join-Path $work "x"
                Expand-Archive -LiteralPath $archive -DestinationPath $x -Force
                $found = Get-ChildItem -LiteralPath $x -Recurse -Filter "knoll.exe" | Select-Object -First 1
                if (-not $found) { Fail "no knoll.exe in $(Split-Path -Leaf $archive)" }
                Move-Item -LiteralPath $found.FullName -Destination $exe
            }

            $newVersion = (& $exe --version 2>$null | Out-String).Trim()
            if (-not $newVersion) { Fail "the binary does not run on this machine (windows/$arch)" }

            $same = (Test-Path -LiteralPath $Target) -and ((Get-FileHash -LiteralPath $Target -Algorithm SHA256).Hash -eq (Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash)
            if ($same) {
                Write-Host "$newVersion is already installed in $Target."
            } else {
                New-Item -ItemType Directory -Path $BinDir -Force | Out-Null
                $tmp = Join-Path $BinDir (".knoll.new." + $PID + ".exe")
                Copy-Item -LiteralPath $exe -Destination $tmp -Force
                if (Test-Path -LiteralPath $Target) {
                    # A running knoll.exe cannot be overwritten, but it can be renamed.
                    $old = Join-Path $BinDir (".knoll.old." + $PID + ".exe")
                    Move-Item -LiteralPath $Target -Destination $old -Force
                    Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
                }
                Move-Item -LiteralPath $tmp -Destination $Target -Force
                Write-Host "Installed $newVersion to $Target."
            }
            if ($Force -and (Test-Path -LiteralPath $AppMarker)) {
                Remove-Item -LiteralPath $AppMarker -Force   # the desktop app now treats this copy as not its own
            }

            if ($NoPath) {
                if (-not (Test-OnPath $env:Path $BinDir)) { Write-Host "$BinDir is not on your PATH (-NoPath)." }
            } else {
                $userPath = Get-UserPath
                if (-not (Test-OnPath $userPath $BinDir)) {
                    $newPath = if ($userPath) { $userPath.TrimEnd(";") + ";" + $BinDir } else { $BinDir }
                    [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
                    Write-Host "Added $BinDir to your user PATH. Open a new terminal to use knoll."
                }
                if (-not (Test-OnPath $env:Path $BinDir)) { $env:Path = $env:Path.TrimEnd(";") + ";" + $BinDir }
            }
        } finally {
            Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
        }
    }

    # Add-Link links this machine to the team of the pairing code.
    function Add-Link {
        Write-Host "Linking this machine to $Relay..."
        if ($DryRun) { Write-Host "would run: $Target link add --relay $Relay --code <code>"; return }
        $out = (& $Target link add --relay $Relay --code $Pair 2>&1 | Out-String).Trim()
        if ($LASTEXITCODE -eq 0) { Write-Host $out; return }
        $links = (& $Target link ls --json 2>$null | Out-String) -replace "\s", ""
        if ($links.Contains('"relay_url":"' + $Relay + '"')) { Write-Host "This machine already has a link to $Relay. Kept it."; return }
        Fail "knoll link add failed: $out. A code works one time for 15 minutes: make a new code in the Add a node dialog."
    }

    $TaskName = "Knoll"

    # Install-Service runs knoll serve at logon of this user, without a window, and starts it now.
    function Install-Service {
        $conhost = Join-Path $env:SystemRoot "System32\conhost.exe"
        if (Test-Path -LiteralPath $conhost) {
            $action = New-ScheduledTaskAction -Execute $conhost -Argument "--headless `"$Target`" serve"
        } else {
            $action = New-ScheduledTaskAction -Execute $Target -Argument "serve"
        }
        $user = "$env:USERDOMAIN\$env:USERNAME"
        if ($DryRun) {
            Write-Host "would register the scheduled task $TaskName for $($user): at logon, run $($action.Execute) $($action.Arguments)"
            Write-Host "would run: Start-ScheduledTask -TaskName $TaskName"
            return
        }
        $trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
        $settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -StartWhenAvailable
        $principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
        Stop-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
        Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Description "Knoll (knoll serve)" -Force | Out-Null
        Start-ScheduledTask -TaskName $TaskName
        Write-Host "Service: the scheduled task $TaskName runs knoll serve at logon. Remove it: Unregister-ScheduledTask -TaskName $TaskName"
    }

    if ($SkipInstall) {
        if (-not (Test-Path -LiteralPath $Target)) {
            $cmd = Get-Command knoll.exe -ErrorAction SilentlyContinue
            if (-not $cmd) { Fail "-SkipInstall: knoll.exe is not installed (not in $BinDir, not on PATH)" }
            $Target = $cmd.Source
        }
        Write-Host "Using $Target."
    } elseif ($DryRun) {
        if ($FromFile) { $from = $FromFile } elseif ($ReleaseBase) { $from = $ReleaseBase } else { $from = $Releases }
        Write-Host "would download knoll_<version>_windows_$arch.zip from $from, check it with SHA256SUMS and install it to $Target"
    } else {
        Install-Binary
    }
    if ($Pair) { Add-Link }
    if ($Service) { Install-Service }
    if ($DryRun) {
        Write-Host "Dry run: nothing changed."
    } elseif ($Pair -and $Service) {
        Write-Host "Done. The node connects to $Relay in a few seconds."
    } elseif ($Pair) {
        Write-Host "Next: run knoll serve to connect this machine to $Relay."
    } elseif (-not $Service) {
        Write-Host "Next: knoll login --relay <relay URL>, or knoll serve to run dens on this machine."
    }
}

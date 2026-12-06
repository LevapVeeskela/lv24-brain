#Requires -Version 5.1
<#
.SYNOPSIS
Installs the LV24 Brain engine on Windows.

.DESCRIPTION
Installs the brain.exe binary from a GitHub release (or a local file), verifies
its SHA-256 checksum, writes brain.yaml, optionally adds the install directory
to the user PATH, and optionally installs the OpenCode handoff hook.

The installer never asks for, writes, or logs secrets. Git mode uses the
existing Git credential helper; server mode uses `brain login`, BRAIN_TOKEN, or
`brain secret set server-token`.

.PARAMETER Mode
Install mode: local, git, or server. Prompted when omitted unless -Yes is set.

.PARAMETER DataDir
Brain data directory. Defaults to %USERPROFILE%\brain (local) or
%USERPROFILE%\brain-data (git). Not written for server mode.

.PARAMETER RepoUrl
Private data repository URL for git mode. The installer runs git clone when the
target data directory is empty or absent.

.PARAMETER ServerUrl
Brain server base URL for server mode.

.PARAMETER Channel
Update channel recorded in brain.yaml: stable or beta.

.PARAMETER Version
Release version to install (for example 1.2.3) or latest.

.PARAMETER SourceBinary
Install a local brain.exe instead of downloading a release.

.PARAMETER Sha256
Expected SHA-256 for -SourceBinary or as an override for the release asset.

.PARAMETER OverwriteConfig
Replace an existing brain.yaml. Off by default: a reinstall keeps the existing
configuration and prints a note instead.

.PARAMETER Force
Reinstall the binary even when it already reports the selected version.

.PARAMETER Uninstall
Remove brain.exe (and its .previous/.new leftovers) from -InstallDir, the
installer's user PATH entry, and the OpenCode hook when it is the brain one.
Never removes brain.yaml, the data directory, secrets, or ~/.claude and
~/.codex settings. Requires -Yes when input is not interactive.

.EXAMPLE
.\install.ps1 -Uninstall -Yes

.EXAMPLE
.\install.ps1 -Mode local -InstallOpenCodeHook

.EXAMPLE
.\install.ps1 -Mode git -RepoUrl git@github.com:example/brain-data.git

.EXAMPLE
.\install.ps1 -Mode server -ServerUrl https://brain.example.com

.NOTES
No secrets are stored by this script. Keep .env files and tokens out of any
brain data repository.
#>
[CmdletBinding()]
param(
    [ValidateSet('local', 'git', 'server')]
    [string]$Mode,

    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA 'Programs\lv24-brain'),

    [string]$DataDir,

    [string]$RepoUrl,

    [string]$ServerUrl,

    [ValidateSet('stable', 'beta')]
    [string]$Channel = 'stable',

    [string]$Version = 'latest',

    [string]$Repo = 'LevapVeeskela/lv24-brain',

    [string]$SourceBinary,

    [string]$Sha256,

    [switch]$InstallOpenCodeHook,

    [switch]$NoPath,

    [switch]$SkipChecksum,

    [switch]$OverwriteConfig,

    [switch]$Force,

    [switch]$Uninstall,

    [switch]$Yes
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Older hosts keep their configured protocol.
}

$script:Headers = @{
    'User-Agent' = 'lv24-brain-installer'
    'Accept'     = 'application/vnd.github+json'
}
$script:StageRoot = Join-Path $env:TEMP ('lv24-brain-install-' + [Guid]::NewGuid().ToString('N'))
$script:CreatedStageRoot = $false

function Write-Step {
    param([Parameter(Mandatory = $true)][string]$Text)
    Write-Host "==> $Text"
}

function Write-Note {
    param([Parameter(Mandatory = $true)][string]$Text)
    Write-Host "    $Text"
}

function Get-Field {
    param(
        [Parameter(Mandatory = $true)]$Object,
        [Parameter(Mandatory = $true)][string]$Name
    )
    $property = $Object.PSObject.Properties[$Name]
    if ($null -eq $property) {
        return $null
    }
    return $property.Value
}

function Get-PlatformArchitecture {
    $architecture = $env:PROCESSOR_ARCHITECTURE
    if ($env:PROCESSOR_ARCHITEW6432) {
        $architecture = $env:PROCESSOR_ARCHITEW6432
    }
    switch ($architecture.ToUpperInvariant()) {
        'AMD64' { return 'amd64' }
        'ARM64' { return 'arm64' }
        default { throw "Unsupported Windows architecture: $architecture. Releases cover amd64 and arm64." }
    }
}

function Resolve-InstallMode {
    param(
        [string]$RequestedMode,
        [switch]$NonInteractive
    )
    if ($RequestedMode) {
        return $RequestedMode
    }
    if ($NonInteractive) {
        return 'local'
    }
    Write-Host 'Choose an install mode:'
    Write-Host '  1) local  - this machine only, Markdown files'
    Write-Host '  2) git    - shared private data repository (team default)'
    Write-Host '  3) server - connect to a team brain server'
    $choice = Read-Host 'Mode [1]'
    switch ($choice.Trim().ToLowerInvariant()) {
        '' { return 'local' }
        '1' { return 'local' }
        'local' { return 'local' }
        '2' { return 'git' }
        'git' { return 'git' }
        '3' { return 'server' }
        'server' { return 'server' }
        default { throw "Unknown mode choice: $choice" }
    }
}

function Resolve-ServerUrl {
    param(
        [string]$Value,
        [switch]$NonInteractive
    )
    if (-not $Value -and -not $NonInteractive) {
        $Value = Read-Host 'Brain server URL (https://...)'
    }
    if (-not $Value) {
        throw 'Server mode requires -ServerUrl.'
    }
    $uri = $null
    if (-not [Uri]::TryCreate($Value, [UriKind]::Absolute, [ref]$uri)) {
        throw "Invalid server URL: $Value"
    }
    if ($uri.Scheme -ne 'https' -and $uri.Scheme -ne 'http') {
        throw 'Server URL must use http or https.'
    }
    return $Value.TrimEnd('/')
}

function Resolve-DataDir {
    param(
        [string]$Requested,
        [string]$SelectedMode
    )
    if ($Requested) {
        return [IO.Path]::GetFullPath($Requested)
    }
    if ($SelectedMode -eq 'git') {
        return [IO.Path]::GetFullPath((Join-Path $env:USERPROFILE 'brain-data'))
    }
    return [IO.Path]::GetFullPath((Join-Path $env:USERPROFILE 'brain'))
}

function Invoke-Download {
    param(
        [Parameter(Mandatory = $true)][string]$Uri,
        [Parameter(Mandatory = $true)][string]$Destination
    )
    if (-not $Uri.StartsWith('https://', [StringComparison]::OrdinalIgnoreCase)) {
        throw "Refusing non-HTTPS download URL: $Uri"
    }
    Invoke-WebRequest -Uri $Uri -OutFile $Destination -Headers $script:Headers -UseBasicParsing
}

function ConvertTo-SemVer {
    # Returns Major/Minor/Patch (int64) and Pre (prerelease text, '' for a release),
    # or $null when the text is not a semantic version. A leading v and +build are allowed.
    param([AllowNull()][string]$Text)
    if (-not $Text) {
        return $null
    }
    $match = [regex]::Match($Text, '^v?([0-9]+)\.([0-9]+)\.([0-9]+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$')
    if (-not $match.Success) {
        return $null
    }
    return [pscustomobject]@{
        Major = [int64]$match.Groups[1].Value
        Minor = [int64]$match.Groups[2].Value
        Patch = [int64]$match.Groups[3].Value
        Pre   = [string]$match.Groups[4].Value
    }
}

function Compare-PreIdentifier {
    param([string]$Left, [string]$Right)
    $leftNumeric = $Left -match '^[0-9]+$'
    $rightNumeric = $Right -match '^[0-9]+$'
    if ($leftNumeric -and $rightNumeric) {
        if ([int64]$Left -lt [int64]$Right) { return -1 }
        if ([int64]$Left -gt [int64]$Right) { return 1 }
        return 0
    }
    if ($leftNumeric) { return -1 }
    if ($rightNumeric) { return 1 }
    return [Math]::Sign([string]::CompareOrdinal($Left, $Right))
}

function Compare-SemVer {
    # SemVer 2.0 precedence: returns -1, 0, or 1 for $Left against $Right.
    param([Parameter(Mandatory = $true)][string]$Left, [Parameter(Mandatory = $true)][string]$Right)
    $a = ConvertTo-SemVer $Left
    $b = ConvertTo-SemVer $Right
    if (-not $a -or -not $b) {
        throw "Not a semantic version: $Left or $Right"
    }
    foreach ($field in @('Major', 'Minor', 'Patch')) {
        if ($a.$field -lt $b.$field) { return -1 }
        if ($a.$field -gt $b.$field) { return 1 }
    }
    if (-not $a.Pre -and -not $b.Pre) { return 0 }
    if (-not $a.Pre) { return 1 }
    if (-not $b.Pre) { return -1 }
    $leftIds = @($a.Pre -split '\.')
    $rightIds = @($b.Pre -split '\.')
    $count = [Math]::Min($leftIds.Count, $rightIds.Count)
    for ($i = 0; $i -lt $count; $i++) {
        $order = Compare-PreIdentifier $leftIds[$i] $rightIds[$i]
        if ($order -ne 0) { return $order }
    }
    if ($leftIds.Count -eq $rightIds.Count) { return 0 }
    if ($leftIds.Count -lt $rightIds.Count) { return -1 }
    return 1
}

function Get-Release {
    param(
        [Parameter(Mandatory = $true)][string]$Repository,
        [Parameter(Mandatory = $true)][string]$ReleaseVersion,
        [Parameter(Mandatory = $true)][string]$ReleaseChannel
    )
    $uri = "https://api.github.com/repos/$Repository/releases?per_page=100"
    # Windows PowerShell 5.1 returns a JSON array as one object; piping
    # unrolls it so each release is filtered on its own.
    $releases = @((Invoke-RestMethod -Uri $uri -Headers $script:Headers -Method Get) | ForEach-Object { $_ })
    $filtered = @($releases | Where-Object { -not $_.draft })
    if ($ReleaseChannel -eq 'stable') {
        $filtered = @($filtered | Where-Object { -not $_.prerelease })
    }
    if ($ReleaseVersion -ne 'latest') {
        $tag = $ReleaseVersion
        if (-not $tag.StartsWith('v')) {
            $tag = 'v' + $tag
        }
        $match = @($filtered | Where-Object { $_.tag_name -eq $tag -or $_.tag_name -eq $ReleaseVersion }) | Select-Object -First 1
        if (-not $match) {
            throw "Release $ReleaseVersion was not found on channel $ReleaseChannel."
        }
        return $match
    }
    # Highest semantic version wins (v0.2.10 > v0.2.9, 1.0.0 > 1.0.0-beta.2),
    # not the newest published_at. Non-semver tags are ignored.
    $latest = $null
    $latestTag = ''
    foreach ($candidate in $filtered) {
        $candidateTag = [string](Get-Field $candidate 'tag_name')
        if (-not (ConvertTo-SemVer $candidateTag)) {
            continue
        }
        if (-not $latest -or (Compare-SemVer $candidateTag $latestTag) -gt 0) {
            $latest = $candidate
            $latestTag = $candidateTag
        }
    }
    if (-not $latest) {
        throw "No releases with a semantic version found on channel $ReleaseChannel."
    }
    return $latest
}

function Get-ReleaseManifest {
    param(
        [Parameter(Mandatory = $true)]$Release
    )
    $manifestAsset = @((Get-Field $Release 'assets') | Where-Object { (Get-Field $_ 'name') -eq 'release.json' }) | Select-Object -First 1
    if (-not $manifestAsset) {
        throw 'The selected release has no release.json manifest.'
    }
    if (-not (Test-Path -LiteralPath $script:StageRoot)) {
        New-Item -ItemType Directory -Path $script:StageRoot -Force | Out-Null
        $script:CreatedStageRoot = $true
    }
    $manifestPath = Join-Path $script:StageRoot 'release.json'
    Invoke-Download -Uri $manifestAsset.browser_download_url -Destination $manifestPath
    return Get-Content -LiteralPath $manifestPath -Raw -Encoding UTF8 | ConvertFrom-Json
}

function Get-ManifestAsset {
    param(
        [Parameter(Mandatory = $true)]$Manifest,
        [Parameter(Mandatory = $true)][string]$Architecture
    )
    $candidates = @((Get-Field $Manifest 'assets') | Where-Object {
            (Get-Field $_ 'os') -eq 'windows' -and
            (Get-Field $_ 'arch') -eq $Architecture -and
            ([string]::IsNullOrEmpty((Get-Field $_ 'kind')) -or (Get-Field $_ 'kind') -eq 'cli' -or (Get-Field $_ 'kind') -eq 'brain')
        })
    if ($candidates.Count -eq 0) {
        throw "Release $($Manifest.version) has no Windows $Architecture CLI asset."
    }
    return $candidates[0]
}

function Get-ChecksumFromFile {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][string]$FileName
    )
    foreach ($line in Get-Content -LiteralPath $Path -Encoding UTF8) {
        $trimmed = $line.Trim()
        if (-not $trimmed -or $trimmed.StartsWith('#')) {
            continue
        }
        $parts = $trimmed -split '\s+', 2
        if ($parts.Count -ne 2) {
            continue
        }
        $name = $parts[1].TrimStart('*')
        if ($name -eq $FileName -and $parts[0] -match '^[0-9a-fA-F]{64}$') {
            return $parts[0].ToLowerInvariant()
        }
    }
    return ''
}

function Assert-FileChecksum {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][string]$Expected
    )
    if (-not $Expected) {
        throw 'No SHA-256 checksum is available for the selected binary.'
    }
    $actual = (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $Expected.ToLowerInvariant()) {
        throw "SHA-256 mismatch: got $actual, expected $($Expected.ToLowerInvariant())."
    }
}

function Install-BrainBinary {
    param(
        [Parameter(Mandatory = $true)][string]$TargetDir,
        [Parameter(Mandatory = $true)][string]$Architecture
    )
    if (-not (Test-Path -LiteralPath $script:StageRoot)) {
        New-Item -ItemType Directory -Path $script:StageRoot -Force | Out-Null
        $script:CreatedStageRoot = $true
    }
    $downloadPath = Join-Path $script:StageRoot 'brain-download.exe'
    $expected = $Sha256

    if ($SourceBinary) {
        $source = (Resolve-Path -LiteralPath $SourceBinary).Path
        Copy-Item -LiteralPath $source -Destination $downloadPath -Force
        Write-Step "Using local binary $source"
    }
    else {
        Write-Step "Looking up release ($Channel, $Version)"
        $release = Get-Release -Repository $Repo -ReleaseVersion $Version -ReleaseChannel $Channel
        $manifest = Get-ReleaseManifest -Release $release
        $manifestVersion = [string](Get-Field $manifest 'version')
        $installedExe = Join-Path $TargetDir 'brain.exe'
        if (-not $Force -and (Test-InstalledVersion -BrainExe $installedExe -Version $manifestVersion)) {
            Write-Step "brain $manifestVersion is already installed at $installedExe (download skipped; use -Force to reinstall)"
            return $installedExe
        }
        $asset = Get-ManifestAsset -Manifest $manifest -Architecture $Architecture
        if (-not $expected) {
            $expected = Get-Field $asset 'sha256'
        }
        $checksumsUrl = Get-Field $manifest 'checksums_url'
        if (-not $expected -and $checksumsUrl) {
            $checksumsPath = Join-Path $script:StageRoot 'checksums.txt'
            Invoke-Download -Uri $checksumsUrl -Destination $checksumsPath
            $expected = Get-ChecksumFromFile -Path $checksumsPath -FileName (Get-Field $asset 'name')
        }
        Write-Step "Downloading brain $($manifest.version) for windows/$Architecture"
        Invoke-Download -Uri (Get-Field $asset 'url') -Destination $downloadPath
    }

    if ($SkipChecksum) {
        Write-Warning 'Checksum verification was skipped by explicit request.'
    }
    else {
        Assert-FileChecksum -Path $downloadPath -Expected $expected
    }

    if (-not (Test-Path -LiteralPath $TargetDir)) {
        New-Item -ItemType Directory -Path $TargetDir -Force | Out-Null
    }
    $brainExe = Join-Path $TargetDir 'brain.exe'
    $staged = Join-Path $TargetDir 'brain.exe.new'
    Copy-Item -LiteralPath $downloadPath -Destination $staged -Force
    try {
        Move-Item -LiteralPath $staged -Destination $brainExe -Force
    }
    catch {
        Remove-Item -LiteralPath $staged -Force -ErrorAction SilentlyContinue
        throw "Could not replace $brainExe. Stop any running brain process and retry. $($_.Exception.Message)"
    }
    return $brainExe
}

function Add-UserPath {
    param([Parameter(Mandatory = $true)][string]$Directory)
    $current = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ($null -eq $current) {
        $current = ''
    }
    $entries = @($current -split ';' | Where-Object { $_ })
    $present = $false
    foreach ($entry in $entries) {
        if ($entry.TrimEnd('\') -ieq $Directory.TrimEnd('\')) {
            $present = $true
            break
        }
    }
    $added = $false
    if (-not $present) {
        $updated = (($entries + $Directory.TrimEnd('\')) -join ';')
        [Environment]::SetEnvironmentVariable('Path', $updated, 'User')
        Write-Step "Added $Directory to the user PATH (open a new terminal to pick it up)"
        $added = $true
    }
    $env:Path = $Directory + ';' + $env:Path
    return $added
}

function Write-BrainConfig {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][string]$SelectedMode,
        [string]$BrainDataDir,
        [string]$BrainServerUrl,
        [Parameter(Mandatory = $true)][string]$UpdateChannel
    )
    $lines = @(
        '# lv24-brain instance configuration',
        "mode: $SelectedMode"
    )
    if ($BrainDataDir) {
        $escaped = $BrainDataDir.Replace("'", "''")
        $lines += "data_dir: '$escaped'"
    }
    if ($BrainServerUrl) {
        $escaped = $BrainServerUrl.Replace("'", "''")
        $lines += "server_url: '$escaped'"
    }
    $lines += 'schema_version: 1'
    $lines += "update_channel: $UpdateChannel"
    $parent = Split-Path -Parent $Path
    if ($parent -and -not (Test-Path -LiteralPath $parent)) {
        New-Item -ItemType Directory -Path $parent -Force | Out-Null
    }
    $encoding = New-Object System.Text.UTF8Encoding($false)
    [IO.File]::WriteAllText($Path, (($lines -join [Environment]::NewLine) + [Environment]::NewLine), $encoding)
}

function Initialize-BrainInstance {
    param(
        [Parameter(Mandatory = $true)][string]$BrainExe,
        [Parameter(Mandatory = $true)][string]$ConfigPath,
        [Parameter(Mandatory = $true)][string]$SelectedMode,
        [string]$BrainDataDir,
        [string]$BrainServerUrl,
        [Parameter(Mandatory = $true)][string]$UpdateChannel
    )
    if ((Test-Path -LiteralPath $ConfigPath) -and -not $OverwriteConfig) {
        Write-Note "Keeping the existing $ConfigPath (reinstall does not overwrite brain.yaml)."
        Write-Note 'Pass -OverwriteConfig to replace it with the values selected by this run.'
        return $ConfigPath
    }
    if ($BrainDataDir -and -not (Test-Path -LiteralPath $BrainDataDir)) {
        New-Item -ItemType Directory -Path $BrainDataDir -Force | Out-Null
    }
    $initArgs = @('init', '--mode', $SelectedMode, '--config', $ConfigPath)
    if ($BrainDataDir) {
        $initArgs += @('--data-dir', $BrainDataDir)
    }
    if ($BrainServerUrl) {
        $initArgs += @('--server-url', $BrainServerUrl)
    }
    try {
        & $BrainExe @initArgs | Out-Null
        if ($LASTEXITCODE -ne 0) {
            Write-Warning "brain init exited with code $LASTEXITCODE; writing brain.yaml directly."
        }
    }
    catch {
        Write-Warning "brain init is not available yet; writing brain.yaml directly."
    }
    Write-BrainConfig -Path $ConfigPath -SelectedMode $SelectedMode -BrainDataDir $BrainDataDir -BrainServerUrl $BrainServerUrl -UpdateChannel $UpdateChannel
    return $ConfigPath
}

function Initialize-GitDataDir {
    param(
        [Parameter(Mandatory = $true)][string]$BrainDataDir,
        [string]$RepositoryUrl
    )
    if (-not $RepositoryUrl) {
        Write-Note "No -RepoUrl supplied; using $BrainDataDir as the data directory."
        if (-not (Test-Path -LiteralPath $BrainDataDir)) {
            New-Item -ItemType Directory -Path $BrainDataDir -Force | Out-Null
        }
        return
    }
    $existing = @()
    if (Test-Path -LiteralPath $BrainDataDir) {
        $existing = @(Get-ChildItem -LiteralPath $BrainDataDir -Force)
    }
    if ($existing.Count -gt 0) {
        Write-Note "Data directory already exists and is not empty; skipping git clone."
        return
    }
    if (-not (Get-Command git -ErrorAction SilentlyContinue)) {
        throw 'Git is required for git mode. Install Git for Windows and retry.'
    }
    Write-Step 'Cloning the private data repository'
    & git clone $RepositoryUrl $BrainDataDir
    if ($LASTEXITCODE -ne 0) {
        throw 'git clone failed. Check your credential helper or SSH key; never embed tokens in the URL.'
    }
}

function Install-OpenCodeHook {
    param(
        [Parameter(Mandatory = $true)][string]$BrainExe,
        [Parameter(Mandatory = $true)][string]$ConfigPath
    )
    $candidates = @(
        (Join-Path $PSScriptRoot 'brain-handoff.js'),
        (Join-Path $PSScriptRoot '..\..\integrations\opencode\brain-handoff.js')
    )
    $template = $null
    foreach ($candidate in $candidates) {
        if (Test-Path -LiteralPath $candidate) {
            $template = (Resolve-Path -LiteralPath $candidate).Path
            break
        }
    }
    if (-not $template) {
        Write-Warning 'brain-handoff.js template was not found next to the installer; skipping the OpenCode hook.'
        return
    }
    $pluginDir = Join-Path $env:USERPROFILE '.config\opencode\plugins'
    if (-not (Test-Path -LiteralPath $pluginDir)) {
        New-Item -ItemType Directory -Path $pluginDir -Force | Out-Null
    }
    $target = Join-Path $pluginDir 'brain-handoff.js'
    if (Test-Path -LiteralPath $target) {
        $backup = $target + '.bak-' + (Get-Date -Format 'yyyyMMddHHmmss')
        Copy-Item -LiteralPath $target -Destination $backup -Force
        Write-Note "Backed up the previous hook to $backup"
    }
    $text = [IO.File]::ReadAllText($template)
    $text = $text.Replace('__BRAIN_BIN__', $BrainExe.Replace('\', '\\'))
    $text = $text.Replace('__BRAIN_CONFIG__', $ConfigPath.Replace('\', '\\'))
    # The same full list "brain agents sync --hooks" writes at capture level
    # metadata; "brain agents sync --hooks-events" narrows it later.
    $text = $text.Replace('__BRAIN_HOOK_EVENTS__', 'start,end,compact,prompt,tool')
    $encoding = New-Object System.Text.UTF8Encoding($false)
    [IO.File]::WriteAllText($target, $text, $encoding)
    Write-Step "Installed the OpenCode handoff hook at $target"
}

function Get-InstalledVersion {
    # Returns the version named by "brain version" (first line), or '' when unavailable.
    param([Parameter(Mandatory = $true)][string]$BrainExe)
    if (-not (Test-Path -LiteralPath $BrainExe)) {
        return ''
    }
    try {
        $line = @(& $BrainExe version 2>$null) | Select-Object -First 1
    }
    catch {
        return ''
    }
    if ($LASTEXITCODE -ne 0 -or -not $line) {
        return ''
    }
    if ([string]$line -match '^brain\s+v?([0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)(?:\+[0-9A-Za-z.-]+)?\s') {
        return $Matches[1]
    }
    return ''
}

function Test-InstalledVersion {
    # True when the binary at BrainExe already reports exactly Version (semver equality).
    param(
        [Parameter(Mandatory = $true)][string]$BrainExe,
        [Parameter(Mandatory = $true)][string]$Version
    )
    $installed = Get-InstalledVersion -BrainExe $BrainExe
    if (-not $installed -or -not (ConvertTo-SemVer $Version)) {
        return $false
    }
    return ((Compare-SemVer $installed $Version) -eq 0)
}

function Remove-UserPath {
    # Removes only the exact Directory entry from the user PATH; other entries keep their order and text.
    param([Parameter(Mandatory = $true)][string]$Directory)
    $current = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ([string]::IsNullOrEmpty($current)) {
        return $false
    }
    $target = $Directory.TrimEnd('\')
    $kept = @()
    $removed = $false
    foreach ($entry in ($current -split ';')) {
        if ($entry -and $entry.TrimEnd('\') -ieq $target) {
            $removed = $true
            continue
        }
        $kept += $entry
    }
    if ($removed) {
        [Environment]::SetEnvironmentVariable('Path', ($kept -join ';'), 'User')
    }
    return $removed
}

function Invoke-Uninstall {
    # Removes brain.exe and its leftovers, the installer's PATH entry, and the brain OpenCode hook.
    # Never touches brain.yaml, the data directory, secrets, or ~/.claude / ~/.codex settings.
    $dir = [IO.Path]::GetFullPath($InstallDir)
    $targets = New-Object System.Collections.Generic.List[string]
    foreach ($name in @('brain.exe', 'brain.exe.previous', 'brain.exe.new')) {
        $candidate = Join-Path $dir $name
        if (Test-Path -LiteralPath $candidate) {
            $targets.Add($candidate)
        }
    }
    if (Test-Path -LiteralPath $dir) {
        foreach ($item in @(Get-ChildItem -LiteralPath $dir -Force -File)) {
            if (($item.Name -like '.brain*-old-*') -or ($item.Name -like '.brain*-new-*')) {
                $targets.Add($item.FullName)
            }
        }
    }
    $markerPath = Join-Path $dir '.path-added'
    $pathAdded = Test-Path -LiteralPath $markerPath
    $hookPath = Join-Path $env:USERPROFILE '.config\opencode\plugins\brain-handoff.js'
    $hookIsBrain = $false
    if (Test-Path -LiteralPath $hookPath) {
        $hookIsBrain = [IO.File]::ReadAllText($hookPath).Contains('LV24 Brain OpenCode hook template')
    }

    if ($targets.Count -eq 0 -and -not $pathAdded -and -not $hookIsBrain) {
        Write-Step "Uninstall: nothing to remove in $dir"
        return
    }

    Write-Step "Uninstalling brain from $dir"
    foreach ($path in $targets) {
        Write-Note "will remove: $path"
    }
    if ($hookIsBrain) {
        Write-Note "will remove: $hookPath (OpenCode hook with the brain marker)"
    }
    if ($pathAdded) {
        if ($NoPath) {
            Write-Note 'user PATH is left unchanged (-NoPath)'
        }
        else {
            Write-Note "will remove $dir from the user PATH (the installer added it)"
        }
    }

    if (-not $Yes) {
        if ([Console]::IsInputRedirected) {
            Write-Host 'Uninstall needs confirmation: rerun with -Yes when input is not interactive.' -ForegroundColor Red
            exit 2
        }
        $answer = [string](Read-Host 'Remove the items listed above? [y/N]')
        if ($answer.Trim() -notmatch '^(y|yes)$') {
            Write-Step 'Uninstall cancelled; nothing was removed.'
            exit 1
        }
    }

    foreach ($path in $targets) {
        Remove-Item -LiteralPath $path -Force
        Write-Note "removed: $path"
    }
    if ($hookIsBrain) {
        Remove-Item -LiteralPath $hookPath -Force
        Write-Note "removed: $hookPath"
    }
    if ($pathAdded -and -not $NoPath) {
        if (Remove-UserPath -Directory $dir) {
            Write-Note "removed $dir from the user PATH"
        }
        else {
            Write-Note 'the user PATH had no entry for this directory'
        }
        Remove-Item -LiteralPath $markerPath -Force
    }

    Write-Host ''
    Write-Step 'Kept (never removed by the uninstaller)'
    Write-Note 'brain.yaml and the data directory (default %USERPROFILE%\brain or %USERPROFILE%\brain-data, or the -DataDir you passed)'
    Write-Note 'secrets, .env files, %USERPROFILE%\.claude and %USERPROFILE%\.codex settings, OpenCode hook backups (*.bak-*)'
    if ($DataDir) {
        Write-Note "To delete data manually after a backup: Remove-Item -Recurse -Force '$DataDir'"
    }
    Write-Note 'Open a new terminal to refresh PATH.'
}

try {
    if ($Uninstall) {
        Invoke-Uninstall
        exit 0
    }
    $Mode = Resolve-InstallMode -RequestedMode $Mode -NonInteractive:$Yes
    if ($Mode -eq 'server') {
        $ServerUrl = Resolve-ServerUrl -Value $ServerUrl -NonInteractive:$Yes
    }

    $installMode = $Mode
    $dataDirectory = $null
    if ($installMode -ne 'server') {
        $dataDirectory = Resolve-DataDir -Requested $DataDir -SelectedMode $installMode
    }
    elseif ($DataDir) {
        $dataDirectory = Resolve-DataDir -Requested $DataDir -SelectedMode $installMode
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $architecture = Get-PlatformArchitecture
    $brainExe = Install-BrainBinary -TargetDir $InstallDir -Architecture $architecture

    if ($installMode -eq 'git') {
        Initialize-GitDataDir -BrainDataDir $dataDirectory -RepositoryUrl $RepoUrl
    }
    $configDir = $dataDirectory
    if (-not $configDir) {
        $configDir = Join-Path $env:USERPROFILE 'brain'
    }
    $configPath = Join-Path $configDir 'brain.yaml'
    Initialize-BrainInstance -BrainExe $brainExe -ConfigPath $configPath -SelectedMode $installMode -BrainDataDir $dataDirectory -BrainServerUrl $ServerUrl -UpdateChannel $Channel | Out-Null

    if (-not $NoPath) {
        if (Add-UserPath -Directory $InstallDir) {
            # Marks the PATH entry as installer-owned so -Uninstall removes only that.
            [IO.File]::WriteAllText((Join-Path $InstallDir '.path-added'), "added by install.ps1`r`n", (New-Object System.Text.UTF8Encoding($false)))
        }
    }

    if (-not $InstallOpenCodeHook -and -not $Yes) {
        $answer = Read-Host 'Install the OpenCode handoff hook? [y/N]'
        if ($answer -match '^(y|yes)$') {
            $InstallOpenCodeHook = $true
        }
    }
    if ($InstallOpenCodeHook) {
        Install-OpenCodeHook -BrainExe $brainExe -ConfigPath $configPath
    }

    Write-Step 'Verifying the installed binary'
    try {
        & $brainExe version | Out-Null
        if ($LASTEXITCODE -ne 0) {
            Write-Warning "brain version exited with code $LASTEXITCODE."
        }
    }
    catch {
        Write-Warning "Could not run brain version: $($_.Exception.Message)"
    }

    Write-Host ''
    Write-Step 'Install complete'
    Write-Note "binary:  $brainExe"
    Write-Note "config:  $configPath"
    if ($dataDirectory) {
        Write-Note "data:    $dataDirectory"
    }
    Write-Note "channel: $Channel"
    Write-Host ''
    if ($installMode -eq 'server') {
        Write-Note "Next: set BRAIN_TOKEN or run: brain secret set server-token; then run brain status."
    }
    else {
        Write-Note "Next: brain status --config `"$configPath`""
        Write-Note "      brain doctor --config `"$configPath`""
    }
    Write-Note 'No secrets were stored. Keep tokens and .env values out of the data repository.'
    exit 0
}
catch {
    Write-Host "Install failed: $($_.Exception.Message)" -ForegroundColor Red
    exit 1
}
finally {
    if ($script:CreatedStageRoot -and (Test-Path -LiteralPath $script:StageRoot)) {
        Remove-Item -LiteralPath $script:StageRoot -Recurse -Force -ErrorAction SilentlyContinue
    }
}

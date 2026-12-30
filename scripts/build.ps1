<#
.SYNOPSIS
Build and install AEM from the current local source checkout.

.DESCRIPTION
Compiles the repository containing this script, installs aem.exe in AEM_HOME\bin,
and configures the current user's AEM environment. An ANDROID_HOME or
ANDROID_SDK_ROOT already set at user or machine scope is kept, and one set only
in the current session is persisted for the user; otherwise both point at
AEM_HOME\current\android. AEM entries are moved to the front of the user Path
(also when an earlier install appended them) without expanding other entries. It does not download an AEM release or
clone from source control.
#>
[CmdletBinding()]
param(
    [string]$AemHome = $(if ($env:AEM_HOME) { $env:AEM_HOME } else { Join-Path $HOME '.aem' })
)

$ErrorActionPreference = 'Stop'

# User environment helpers. Keep these identical in install.ps1, build.ps1 and
# uninstall.ps1. The user Path is read and written through the registry so
# entries such as %USERPROFILE%\bin stay unexpanded and the value keeps its
# REG_EXPAND_SZ type; [Environment]::SetEnvironmentVariable would store an
# expanded REG_SZ copy instead.
function Get-AemUserPath {
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $false)
    if ($null -eq $key) { return '' }
    try {
        $value = $key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        if ($null -eq $value) { return '' }
        return [string]$value
    }
    finally {
        $key.Dispose()
    }
}

function Set-AemUserPath([string]$Value) {
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    if ($null -eq $key) {
        $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    }
    try {
        if ([string]::IsNullOrEmpty($Value)) {
            $key.DeleteValue('Path', $false)
        }
        else {
            $key.SetValue('Path', $Value, [Microsoft.Win32.RegistryValueKind]::ExpandString)
        }
    }
    finally {
        $key.Dispose()
    }
}

function Test-AemPathEntry([string]$Entry, [string]$Target) {
    $normalizedTarget = $Target.TrimEnd('\')
    foreach ($candidate in @($Entry, [Environment]::ExpandEnvironmentVariables($Entry))) {
        if ($candidate.TrimEnd('\') -ieq $normalizedTarget) { return $true }
    }
    return $false
}

# Select-AemUnmanagedPathEntry returns the entries of $Existing that match none
# of $Entries, in their original order and form.
function Select-AemUnmanagedPathEntry([string[]]$Existing, [string[]]$Entries) {
    foreach ($candidate in $Existing) {
        $managed = $false
        foreach ($entry in $Entries) {
            if (Test-AemPathEntry $candidate $entry) { $managed = $true; break }
        }
        if (-not $managed) { $candidate }
    }
}

# Add-AemUserPathEntry puts the AEM entries, in the given order, at the front
# of the user Path so they win over user-level Node or Java entries. Entries
# that are already present (expanded or not, for example appended at the end
# by an older installer) are moved rather than duplicated; all other entries
# keep their order and form. Running it again changes nothing.
function Add-AemUserPathEntry([string[]]$Entries) {
    $currentEntries = @((Get-AemUserPath) -split ';' | Where-Object { $_ })
    $updated = @($Entries) + @(Select-AemUnmanagedPathEntry $currentEntries $Entries)
    if (($updated -join ';') -cne ($currentEntries -join ';')) {
        Set-AemUserPath ($updated -join ';')
    }
    $processEntries = @($env:Path -split ';' | Where-Object { $_ })
    $env:Path = (@($Entries) + @(Select-AemUnmanagedPathEntry $processEntries $Entries)) -join ';'
}

function Remove-AemUserPathEntry([string[]]$Entries) {
    $currentEntries = @((Get-AemUserPath) -split ';' | Where-Object { $_ })
    $remaining = @(Select-AemUnmanagedPathEntry $currentEntries $Entries)
    if ($remaining.Count -ne $currentEntries.Count) {
        Set-AemUserPath ($remaining -join ';')
    }
}

# Send-AemEnvironmentChange broadcasts WM_SETTINGCHANGE so Explorer and newly
# started terminals see the Path that was written directly to the registry.
function Send-AemEnvironmentChange {
    try {
        if (-not ('Aem.Installer.NativeMethods' -as [type])) {
            Add-Type -Namespace Aem.Installer -Name NativeMethods -MemberDefinition @'
[DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
public static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam, uint fuFlags, uint uTimeout, out UIntPtr lpdwResult);
'@
        }
        $result = [UIntPtr]::Zero
        [void][Aem.Installer.NativeMethods]::SendMessageTimeout([IntPtr]0xffff, 0x1A, [UIntPtr]::Zero, 'Environment', 2, 5000, [ref]$result)
    }
    catch {
        Write-Warning "Could not notify running programs about the environment change: $($_.Exception.Message)"
    }
}

$repoRoot = Split-Path -Parent $PSScriptRoot

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw 'Go is required to build AEM from source.'
}
if (-not (Test-Path -LiteralPath (Join-Path $repoRoot 'go.mod') -PathType Leaf)) {
    throw "Could not find go.mod in the AEM source tree: $repoRoot"
}

$binDir = Join-Path $AemHome 'bin'
$targetBinary = Join-Path $binDir 'aem.exe'
New-Item -ItemType Directory -Force -Path $binDir | Out-Null
$temporaryBinary = Join-Path ([System.IO.Path]::GetTempPath()) ('aem-build-' + [guid]::NewGuid().ToString() + '.exe')

# ConvertTo-AemSourceVersion turns `git describe --tags --long --always --dirty`
# output into a version that `aem update` never mistakes for an older release:
# commits past a tag and local changes go into semver build metadata ("+...",
# which semver comparison ignores) instead of a prerelease suffix ("-...", which
# sorts before the tag). For example v1.0.5-3-g65cbfc0-dirty becomes
# 1.0.5+3.g65cbfc0.dirty, v1.0.5-0-g65cbfc0 becomes 1.0.5, and an untagged
# checkout becomes dev+g65cbfc0, which is reported as a development build.
# Keep this in sync with source_build_version in build.sh.
function ConvertTo-AemSourceVersion([string]$Described) {
    $dirty = ''
    if ($Described.EndsWith('-dirty')) {
        $dirty = 'dirty'
        $Described = $Described.Substring(0, $Described.Length - '-dirty'.Length)
    }
    if ($Described -cmatch '^(.+)-([0-9]+)-g([0-9a-f]+)$') {
        $tag = $Matches[1] -replace '^v', ''
        $distance = $Matches[2]
        $hash = $Matches[3]
        $metadata = @()
        if ($distance -ne '0') { $metadata += "$distance.g$hash" }
        if ($dirty) { $metadata += $dirty }
        if ($metadata.Count -gt 0) { return "$tag+$($metadata -join '.')" }
        return $tag
    }
    if ($dirty) { return "dev+g$Described.$dirty" }
    return "dev+g$Described"
}

$buildVersion = 'dev'
$buildCommit = 'none'
if (Get-Command git -ErrorAction SilentlyContinue) {
    $described = & git -C $repoRoot describe --tags --long --always --dirty 2>$null
    if ($LASTEXITCODE -eq 0 -and $described) {
        $buildVersion = ConvertTo-AemSourceVersion (($described | Out-String).Trim())
    }
    $shortCommit = & git -C $repoRoot rev-parse --short HEAD 2>$null
    if ($LASTEXITCODE -eq 0 -and $shortCommit) {
        $buildCommit = ($shortCommit | Out-String).Trim()
    }
}
$buildDate = [DateTime]::UtcNow.ToString("yyyy-MM-dd'T'HH:mm:ss'Z'")
$ldflags = "-s -w -X aem/cmd.Version=$buildVersion -X aem/cmd.Commit=$buildCommit -X aem/cmd.BuildDate=$buildDate"

try {
    Write-Host "Building AEM $buildVersion from $repoRoot..."
    Push-Location $repoRoot
    try {
        & go build -trimpath -ldflags $ldflags -o $temporaryBinary .
        if ($LASTEXITCODE -ne 0) {
            throw "Go build failed with exit code $LASTEXITCODE."
        }
    }
    finally {
        Pop-Location
    }
    Copy-Item -LiteralPath $temporaryBinary -Destination $targetBinary -Force
}
finally {
    Remove-Item -LiteralPath $temporaryBinary -Force -ErrorAction SilentlyContinue
}

$managedAndroidHome = Join-Path $AemHome 'current\android'
$managedEnvironment = [ordered]@{
    AEM_HOME  = $AemHome
    JAVA_HOME = Join-Path $AemHome 'current\java'
}

# Keep an Android SDK the user already configured persistently, at user or
# machine scope (as install.sh does). A value set only in this PowerShell
# session would be gone in every new terminal, so it is persisted at user
# scope instead, as install.sh writes an inherited ANDROID_HOME into env.sh.
# Only when neither variable is set anywhere do ANDROID_HOME and
# ANDROID_SDK_ROOT point at the AEM-managed directory.
$existingAndroid = $null
foreach ($name in @('ANDROID_HOME', 'ANDROID_SDK_ROOT')) {
    foreach ($scope in @('User', 'Machine')) {
        $value = [Environment]::GetEnvironmentVariable($name, $scope)
        if (-not $existingAndroid -and $value -and ($value.TrimEnd('\') -ine $managedAndroidHome)) {
            $existingAndroid = "$name=$value"
        }
    }
}
$sessionAndroidHome = $null
if (-not $existingAndroid) {
    foreach ($name in @('ANDROID_HOME', 'ANDROID_SDK_ROOT')) {
        $value = [Environment]::GetEnvironmentVariable($name, 'Process')
        if (-not $sessionAndroidHome -and $value -and ($value.TrimEnd('\') -ine $managedAndroidHome)) {
            $sessionAndroidHome = $value.TrimEnd('\')
        }
    }
}
$androidHome = $managedAndroidHome
if ($existingAndroid) {
    Write-Host "Keeping the existing Android SDK setting ($existingAndroid)."
}
else {
    if ($sessionAndroidHome) {
        $androidHome = $sessionAndroidHome
        Write-Host "Persisting the Android SDK set in this session for the current user (ANDROID_HOME=$androidHome)."
    }
    $managedEnvironment['ANDROID_HOME'] = $androidHome
    $managedEnvironment['ANDROID_SDK_ROOT'] = $androidHome
}

$statePath = Join-Path $AemHome 'installer-environment.json'
if (-not (Test-Path -LiteralPath $statePath)) {
    $previous = [ordered]@{}
    foreach ($name in @('AEM_HOME', 'JAVA_HOME', 'ANDROID_HOME', 'ANDROID_SDK_ROOT')) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'User')
    }
    [ordered]@{ Version = 1; PreviousEnvironment = $previous } |
        ConvertTo-Json | Set-Content -Encoding UTF8 -LiteralPath $statePath
}
# Record a persisted session SDK so uninstall.ps1 can remove the values (and
# Path entries) the installer wrote for it.
if ($sessionAndroidHome) {
    $state = Get-Content -Raw -LiteralPath $statePath | ConvertFrom-Json
    $state | Add-Member -NotePropertyName AndroidHome -NotePropertyValue $androidHome -Force
    $state | ConvertTo-Json | Set-Content -Encoding UTF8 -LiteralPath $statePath
}

foreach ($entry in $managedEnvironment.GetEnumerator()) {
    [Environment]::SetEnvironmentVariable($entry.Key, $entry.Value, 'User')
    Set-Item -Path "Env:$($entry.Key)" -Value $entry.Value
}

$pathEntries = @(
    $binDir,
    (Join-Path $AemHome 'current\node'),
    (Join-Path $AemHome 'current\java\bin')
)
if (-not $existingAndroid) {
    $pathEntries += @(
        (Join-Path $androidHome 'platform-tools'),
        (Join-Path $androidHome 'cmdline-tools\latest\bin')
    )
}
Add-AemUserPathEntry $pathEntries
Send-AemEnvironmentChange

Write-Host "Built and installed AEM to $targetBinary."
Write-Host 'Open a new terminal to use the persistent environment variables.'

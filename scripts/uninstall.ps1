<#
.SYNOPSIS
Remove AEM's Windows executable and user environment integration.

.PARAMETER RemoveData
Also deletes AEM_HOME and all AEM-managed runtimes, SDKs, caches, and state.
It refuses to delete a drive root, the user profile directory or one of its
parents, a link or junction, or a directory that does not look like an AEM
home (one without sys_installed or installer-environment.json).
#>
[CmdletBinding()]
param(
    [string]$AemHome = $(if ($env:AEM_HOME) { $env:AEM_HOME } else { Join-Path $HOME '.aem' }),
    [switch]$RemoveData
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

# Get-AemRemovalTarget validates AEM_HOME before -RemoveData deletes it and
# returns the full path, or $null when it does not exist. It fails closed.
function Get-AemRemovalTarget([string]$Path) {
    if ([string]::IsNullOrWhiteSpace($Path)) {
        throw 'Refusing to remove AEM_HOME: the path is empty. Nothing was changed.'
    }
    $separators = [char[]]@([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)
    $fullPath = [IO.Path]::GetFullPath($Path)
    $root = [IO.Path]::GetPathRoot($fullPath)
    $target = $fullPath.TrimEnd($separators)
    if (-not $target -or ($root -and $target -ieq $root.TrimEnd($separators))) {
        throw "Refusing to remove AEM_HOME ${fullPath}: it is a drive root. Nothing was changed."
    }
    if (-not (Test-Path -LiteralPath $target)) {
        return $null
    }
    $item = Get-Item -LiteralPath $target -Force
    if (-not $item.PSIsContainer) {
        throw "Refusing to remove AEM_HOME ${target}: it is not a directory. Nothing was changed."
    }
    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) {
        throw "Refusing to remove AEM_HOME ${target}: it is a symbolic link or junction. Delete its target manually. Nothing was changed."
    }
    $separator = [IO.Path]::DirectorySeparatorChar
    foreach ($protected in @($HOME, $env:USERPROFILE, [Environment]::GetFolderPath('UserProfile'))) {
        if ([string]::IsNullOrWhiteSpace($protected)) { continue }
        $protectedPath = [IO.Path]::GetFullPath($protected).TrimEnd($separators) + $separator
        if ($protectedPath.StartsWith($target + $separator, [StringComparison]::OrdinalIgnoreCase)) {
            throw "Refusing to remove AEM_HOME ${target}: it is your user profile directory or one of its parents. Nothing was changed."
        }
    }
    $looksLikeAemHome = (Test-Path -LiteralPath (Join-Path $target 'sys_installed') -PathType Container) -or
        (Test-Path -LiteralPath (Join-Path $target 'installer-environment.json') -PathType Leaf)
    if (-not $looksLikeAemHome) {
        throw "Refusing to remove AEM_HOME ${target}: it does not look like an AEM home (no sys_installed or installer-environment.json). Nothing was changed."
    }
    return $target
}

# Validate -RemoveData before changing anything so an unsafe AEM_HOME leaves
# the environment and executable untouched.
$removalTarget = $null
if ($RemoveData) {
    $removalTarget = Get-AemRemovalTarget $AemHome
}

$state = $null
$statePath = Join-Path $AemHome 'installer-environment.json'
if (Test-Path -LiteralPath $statePath) {
    $state = Get-Content -Raw -LiteralPath $statePath | ConvertFrom-Json
}

# The installer points ANDROID_HOME at the managed directory, or at an SDK
# that was set only in the installing session, which it records as
# AndroidHome in the state file. Path entries for both are removed, since an
# earlier install may have used the managed directory.
$managedAndroidHome = Join-Path $AemHome 'current\android'
$androidHome = $managedAndroidHome
if ($state -and $state.AndroidHome) {
    $androidHome = [string]$state.AndroidHome
}
$managedEnvironment = [ordered]@{
    AEM_HOME         = $AemHome
    JAVA_HOME        = Join-Path $AemHome 'current\java'
    ANDROID_HOME     = $androidHome
    ANDROID_SDK_ROOT = $androidHome
}
$pathEntries = @(
    (Join-Path $AemHome 'bin'),
    (Join-Path $AemHome 'current\node'),
    (Join-Path $AemHome 'current\java\bin'),
    (Join-Path $managedAndroidHome 'platform-tools'),
    (Join-Path $managedAndroidHome 'cmdline-tools\latest\bin')
)
if ($androidHome -ine $managedAndroidHome) {
    $pathEntries += @(
        (Join-Path $androidHome 'platform-tools'),
        (Join-Path $androidHome 'cmdline-tools\latest\bin')
    )
}

# Only variables that still hold the value the installer wrote are restored or
# removed, so an ANDROID_HOME the installer kept (or one the user changed
# afterwards) is left alone.
foreach ($entry in $managedEnvironment.GetEnumerator()) {
    $currentValue = [Environment]::GetEnvironmentVariable($entry.Key, 'User')
    if (-not $currentValue -or ($currentValue.TrimEnd('\') -ine $entry.Value.TrimEnd('\'))) {
        continue
    }
    $previousValue = $null
    if ($state -and $state.PreviousEnvironment) {
        $previousValue = $state.PreviousEnvironment.($entry.Key)
    }
    [Environment]::SetEnvironmentVariable($entry.Key, $previousValue, 'User')
    if ($null -eq $previousValue) {
        Remove-Item -Path "Env:$($entry.Key)" -ErrorAction SilentlyContinue
    }
    else {
        Set-Item -Path "Env:$($entry.Key)" -Value $previousValue
    }
}
if ($state) {
    Remove-Item -Force -LiteralPath $statePath
}

Remove-AemUserPathEntry $pathEntries
Send-AemEnvironmentChange

Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $AemHome 'bin\aem.exe')
# The lock `aem update` keeps next to the executable.
Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $AemHome 'bin\.aem.exe.update.lock')
Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $AemHome 'bin')

if ($RemoveData) {
    if ($removalTarget) {
        # Unlink the runtime links first so removal never descends into a
        # junction or symbolic link target outside AEM_HOME.
        $currentRoot = Join-Path $removalTarget 'current'
        if (Test-Path -LiteralPath $currentRoot -PathType Container) {
            $links = @(Get-ChildItem -LiteralPath $currentRoot -Force |
                Where-Object { $_.Attributes -band [IO.FileAttributes]::ReparsePoint })
            foreach ($link in $links) {
                if ($link.PSIsContainer) {
                    [IO.Directory]::Delete($link.FullName, $false)
                }
                else {
                    [IO.File]::Delete($link.FullName)
                }
            }
        }
        Remove-Item -Recurse -Force -LiteralPath $removalTarget
        Write-Host "Removed AEM and all managed data from $removalTarget."
    }
    else {
        Write-Host "Removed the AEM executable. $AemHome does not exist, so there was no managed data to remove."
    }
}
else {
    Write-Host "Removed the AEM executable. Managed data in $AemHome was retained."
    Write-Host 'Use -RemoveData to delete managed runtimes and SDKs as well.'
}

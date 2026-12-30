<#
.SYNOPSIS
Download and install a released AEM binary for the current Windows user.

.DESCRIPTION
Downloads the latest AEM release (or a selected version), installs aem.exe in
AEM_HOME\bin, and sets persistent user environment
variables for AEM, Node, Java, and the Android SDK. An ANDROID_HOME or
ANDROID_SDK_ROOT already set at user or machine scope is kept, and one set only
in the current session is persisted for the user; otherwise both point at
AEM_HOME\current\android. AEM entries are moved to the front of the user Path
(also when an earlier install appended them) without expanding other entries. Restart terminals after running it so they
receive the updated environment.
#>
[CmdletBinding()]
param(
    [string]$AemHome = $(if ($env:AEM_HOME) { $env:AEM_HOME } else { Join-Path $HOME '.aem' }),
    [string]$Version = 'latest'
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

# >>> aem release signature helpers >>>
# Releases publish checksums.txt.sig, an Ed25519 signature of checksums.txt
# written by internal/tools/releasesign as one line
# "aem-ed25519 <keyid> <base64 signature>". PowerShell and .NET have no
# built-in Ed25519, so Test-AemReleaseSignature verifies it (RFC 8032, with a
# canonical S, checked like Go's crypto/ed25519) with BigInteger arithmetic.
# Keep $trustedReleaseKeys in sync with internal/selfupdate/trusted_keys.go;
# TestInstallScriptsTrustTheSameKeys checks that, and
# TestInstallPowerShellVerifiesSignatures runs these helpers against
# signatures made by the Go code.
$trustedReleaseKeys = @(
    'CotjYqFO424A4JWN9Y4wuitSkQXJYhEn14cXnuDAIEk=' # key id 7d0d1cc48ace7506
)

try { Add-Type -AssemblyName System.Numerics -ErrorAction Stop } catch { }

function ConvertFrom-AemLittleEndian([byte[]]$Bytes, [int]$Offset, [int]$Count) {
    # The extra zero byte keeps the value unsigned.
    $buffer = New-Object byte[] ($Count + 1)
    [Array]::Copy($Bytes, $Offset, $buffer, 0, $Count)
    return [System.Numerics.BigInteger]::new($buffer)
}

function ConvertTo-AemLittleEndian([System.Numerics.BigInteger]$Value) {
    $raw = $Value.ToByteArray()
    $bytes = New-Object byte[] 32
    [Array]::Copy($raw, $bytes, [Math]::Min($raw.Length, 32))
    return , $bytes
}

$script:AemEdP = [System.Numerics.BigInteger]::Subtract([System.Numerics.BigInteger]::Pow(2, 255), 19)
$script:AemEdL = [System.Numerics.BigInteger]::Add([System.Numerics.BigInteger]::Pow(2, 252), [System.Numerics.BigInteger]::Parse('27742317777372353535851937790883648493'))

function Get-AemEdInverse([System.Numerics.BigInteger]$Value) {
    return [System.Numerics.BigInteger]::ModPow($Value, [System.Numerics.BigInteger]::Subtract($script:AemEdP, 2), $script:AemEdP)
}

$script:AemEdD = [System.Numerics.BigInteger]::Remainder(
    [System.Numerics.BigInteger]::Multiply([System.Numerics.BigInteger]::Subtract($script:AemEdP, 121665), (Get-AemEdInverse 121666)),
    $script:AemEdP)
$script:AemEdD2 = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($script:AemEdD, 2), $script:AemEdP)

# Get-AemEdX recovers the x coordinate with the given low bit for y, or
# returns $null when y is not on the curve.
function Get-AemEdX([System.Numerics.BigInteger]$Y, [int]$Sign) {
    $p = $script:AemEdP
    $yy = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($Y, $Y), $p)
    $u = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Add($yy, [System.Numerics.BigInteger]::Subtract($p, 1)), $p)
    $v = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Add([System.Numerics.BigInteger]::Multiply($script:AemEdD, $yy), 1), $p)
    $xx = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($u, (Get-AemEdInverse $v)), $p)
    $x = [System.Numerics.BigInteger]::ModPow($xx, [System.Numerics.BigInteger]::Divide([System.Numerics.BigInteger]::Add($p, 3), 8), $p)
    if ([System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($x, $x), $p) -ne $xx) {
        $i = [System.Numerics.BigInteger]::ModPow(2, [System.Numerics.BigInteger]::Divide([System.Numerics.BigInteger]::Subtract($p, 1), 4), $p)
        $x = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($x, $i), $p)
    }
    if ([System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($x, $x), $p) -ne $xx) { return $null }
    if ($x.IsZero -and $Sign -eq 1) { return $null }
    if ([int]($x.IsEven -eq $false) -ne $Sign) { $x = [System.Numerics.BigInteger]::Subtract($p, $x) }
    return $x
}

# Add-AemEdPoint adds two points in extended twisted Edwards coordinates
# (X, Y, Z, T), all reduced modulo p.
function Add-AemEdPoint($A, $B) {
    $p = $script:AemEdP
    $va = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply(
            [System.Numerics.BigInteger]::Subtract([System.Numerics.BigInteger]::Add($A[1], $p), $A[0]),
            [System.Numerics.BigInteger]::Subtract([System.Numerics.BigInteger]::Add($B[1], $p), $B[0])), $p)
    $vb = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply(
            [System.Numerics.BigInteger]::Add($A[1], $A[0]), [System.Numerics.BigInteger]::Add($B[1], $B[0])), $p)
    $vc = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply(
            [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($A[3], $script:AemEdD2), $p), $B[3]), $p)
    $vd = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply([System.Numerics.BigInteger]::Multiply($A[2], 2), $B[2]), $p)
    $ve = [System.Numerics.BigInteger]::Subtract([System.Numerics.BigInteger]::Add($vb, $p), $va)
    $vf = [System.Numerics.BigInteger]::Subtract([System.Numerics.BigInteger]::Add($vd, $p), $vc)
    $vg = [System.Numerics.BigInteger]::Add($vd, $vc)
    $vh = [System.Numerics.BigInteger]::Add($vb, $va)
    return , @(
        [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($ve, $vf), $p),
        [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($vg, $vh), $p),
        [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($vf, $vg), $p),
        [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($ve, $vh), $p)
    )
}

# Test-AemEd25519 reports whether Signature (64 bytes) is a valid Ed25519
# signature of Message by PublicKey (32 bytes). It computes [S]B - [k]A and
# compares its encoding with R.
function Test-AemEd25519([byte[]]$PublicKey, [byte[]]$Message, [byte[]]$Signature) {
    if ($PublicKey.Length -ne 32 -or $Signature.Length -ne 64) { return $false }
    $p = $script:AemEdP
    $s = ConvertFrom-AemLittleEndian $Signature 32 32
    if ($s -ge $script:AemEdL) { return $false }
    $keyCopy = [byte[]]$PublicKey.Clone()
    $keySign = ($keyCopy[31] -shr 7) -band 1
    $keyCopy[31] = $keyCopy[31] -band 0x7f
    $ay = ConvertFrom-AemLittleEndian $keyCopy 0 32
    if ($ay -ge $p) { return $false }
    $ax = Get-AemEdX $ay $keySign
    if ($null -eq $ax) { return $false }
    $nx = [System.Numerics.BigInteger]::Subtract($p, $ax)
    $negA = @($nx, $ay, [System.Numerics.BigInteger]::One, [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($nx, $ay), $p))

    $by = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply(4, (Get-AemEdInverse 5)), $p)
    $bx = Get-AemEdX $by 0
    $base = @($bx, $by, [System.Numerics.BigInteger]::One, [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($bx, $by), $p))

    $hashInput = New-Object byte[] (64 + $Message.Length)
    [Array]::Copy($Signature, 0, $hashInput, 0, 32)
    [Array]::Copy($PublicKey, 0, $hashInput, 32, 32)
    [Array]::Copy($Message, 0, $hashInput, 64, $Message.Length)
    $sha512 = [System.Security.Cryptography.SHA512]::Create()
    try { $digest = $sha512.ComputeHash($hashInput) } finally { $sha512.Dispose() }
    $k = [System.Numerics.BigInteger]::Remainder((ConvertFrom-AemLittleEndian $digest 0 64), $script:AemEdL)
    $kBytes = ConvertTo-AemLittleEndian $k
    $sBytes = ConvertTo-AemLittleEndian $s

    $q = @([System.Numerics.BigInteger]::Zero, [System.Numerics.BigInteger]::One, [System.Numerics.BigInteger]::One, [System.Numerics.BigInteger]::Zero)
    for ($bit = 255; $bit -ge 0; $bit--) {
        $q = Add-AemEdPoint $q $q
        if ((($sBytes[$bit -shr 3] -shr ($bit -band 7)) -band 1) -eq 1) { $q = Add-AemEdPoint $q $base }
        if ((($kBytes[$bit -shr 3] -shr ($bit -band 7)) -band 1) -eq 1) { $q = Add-AemEdPoint $q $negA }
    }
    $zInverse = Get-AemEdInverse $q[2]
    $x = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($q[0], $zInverse), $p)
    $y = [System.Numerics.BigInteger]::Remainder([System.Numerics.BigInteger]::Multiply($q[1], $zInverse), $p)
    $encoded = ConvertTo-AemLittleEndian $y
    if (-not $x.IsEven) { $encoded[31] = $encoded[31] -bor 0x80 }
    for ($i = 0; $i -lt 32; $i++) {
        if ($encoded[$i] -ne $Signature[$i]) { return $false }
    }
    return $true
}

# Test-AemReleaseSignature checks that the checksums.txt.sig file at
# SignaturePath is a valid signature of the file at ChecksumsPath by one of
# $trustedReleaseKeys and returns the signing key id. It throws otherwise.
function Test-AemReleaseSignature([string]$ChecksumsPath, [string]$SignaturePath) {
    $signatureBytes = [System.IO.File]::ReadAllBytes($SignaturePath)
    if ($signatureBytes.Length -gt 4096) { throw 'checksums.txt.sig is larger than 4096 bytes.' }
    $line = [System.Text.Encoding]::ASCII.GetString($signatureBytes)
    if ($line.EndsWith("`n")) { $line = $line.Substring(0, $line.Length - 1) }
    if ($line.EndsWith("`r")) { $line = $line.Substring(0, $line.Length - 1) }
    $fields = $line.Split(' ')
    if ($line -match "[`r`n]" -or $fields.Count -ne 3 -or $fields[0] -cne 'aem-ed25519' -or
        $fields[1] -cnotmatch '^[0-9a-f]{16}$' -or $fields[2] -cnotmatch '^[A-Za-z0-9+/]{86}==$') {
        throw 'checksums.txt.sig is not a valid aem-ed25519 signature line.'
    }
    $keyId = $fields[1]
    $signature = [Convert]::FromBase64String($fields[2])
    $sha256 = [System.Security.Cryptography.SHA256]::Create()
    try {
        foreach ($encodedKey in $trustedReleaseKeys) {
            $publicKey = [Convert]::FromBase64String($encodedKey)
            $idBytes = $sha256.ComputeHash($publicKey)
            $id = -join ($idBytes[0..7] | ForEach-Object { $_.ToString('x2') })
            if ($id -cne $keyId) { continue }
            $message = [System.IO.File]::ReadAllBytes($ChecksumsPath)
            if (-not (Test-AemEd25519 $publicKey $message $signature)) {
                throw "checksums.txt.sig is not a valid signature of checksums.txt by key $keyId."
            }
            return $keyId
        }
    }
    finally {
        $sha256.Dispose()
    }
    throw "checksums.txt.sig was made by key $keyId, which is not a trusted aem release key."
}
# <<< aem release signature helpers <<<

$githubRepository = 'Adaptive-Cloud/aem-go'

if ($Version -ne 'latest' -and $Version -notmatch '^[0-9A-Za-z._-]+$') {
    throw "Invalid version: $Version"
}

$binDir = Join-Path $AemHome 'bin'
New-Item -ItemType Directory -Force -Path $binDir | Out-Null
$targetBinary = Join-Path $binDir 'aem.exe'
$temporaryDirectory = Join-Path ([System.IO.Path]::GetTempPath()) ('aem-install-' + [guid]::NewGuid().ToString())

try {
    if ($Version -eq 'latest') {
        $releaseApi = "https://api.github.com/repos/$githubRepository/releases/latest"
    }
    else {
        $releaseApi = "https://api.github.com/repos/$githubRepository/releases/tags/v$Version"
    }
    $release = Invoke-RestMethod -Uri $releaseApi -Headers @{ Accept = 'application/vnd.github+json' }
    # PROCESSOR_ARCHITEW6432 reports the native architecture when this script is
    # running in a 32-bit PowerShell process on 64-bit Windows. Avoid relying on
    # RuntimeInformation here: its OSArchitecture value is null on some older
    # Windows PowerShell/.NET combinations.
    $processorArchitecture = if ($env:PROCESSOR_ARCHITEW6432) {
        $env:PROCESSOR_ARCHITEW6432
    }
    elseif ($env:PROCESSOR_ARCHITECTURE) {
        $env:PROCESSOR_ARCHITECTURE
    }
    else {
        throw 'Could not determine the Windows processor architecture. Set PROCESSOR_ARCHITECTURE and retry.'
    }
    $architecture = switch -Regex ($processorArchitecture) {
        '^(AMD64|X64)$' { 'amd64'; break }
        '^ARM64$' { 'arm64'; break }
        default { throw "Unsupported CPU architecture: $processorArchitecture" }
    }
    $archiveVersion = $release.tag_name -replace '^v', ''
    $archiveName = "aem_${archiveVersion}_windows_${architecture}.zip"
    $archive = $release.assets | Where-Object { $_.name -eq $archiveName } | Select-Object -First 1
    $checksums = $release.assets | Where-Object { $_.name -eq 'checksums.txt' } | Select-Object -First 1
    $signatureAsset = $release.assets | Where-Object { $_.name -eq 'checksums.txt.sig' } | Select-Object -First 1
    if (-not $archive -or -not $checksums) {
        throw "Release $($release.tag_name) does not contain $archiveName and checksums.txt."
    }

    # Like `aem update` and install.sh, refuse a release without
    # checksums.txt.sig unless AEM_ALLOW_UNSIGNED_UPDATE=1 explicitly allows
    # one (releases published before release signing have none). A present
    # signature must verify; an invalid or untrusted one is always fatal.
    if (-not $signatureAsset) {
        if ($env:AEM_ALLOW_UNSIGNED_UPDATE -eq '1') {
            Write-Warning "Release $($release.tag_name) has no checksums.txt.sig. AEM_ALLOW_UNSIGNED_UPDATE=1 is set, so its checksums are NOT verified against the aem release signing key."
        }
        else {
            throw "Release $($release.tag_name) has no checksums.txt.sig, so its checksums cannot be verified against the aem release signing key; refusing to install. Releases published before release signing are unsigned. To install one anyway, set `$env:AEM_ALLOW_UNSIGNED_UPDATE = '1' and rerun (only if you trust that release)."
        }
    }

    New-Item -ItemType Directory -Force -Path $temporaryDirectory | Out-Null
    $archivePath = Join-Path $temporaryDirectory $archiveName
    $checksumsPath = Join-Path $temporaryDirectory 'checksums.txt'
    $signaturePath = Join-Path $temporaryDirectory 'checksums.txt.sig'
    Invoke-WebRequest -Uri $checksums.browser_download_url -OutFile $checksumsPath
    if ($signatureAsset) {
        Invoke-WebRequest -Uri $signatureAsset.browser_download_url -OutFile $signaturePath
        try {
            $signingKeyId = Test-AemReleaseSignature $checksumsPath $signaturePath
        }
        catch {
            throw "Signature verification of checksums.txt failed for release $($release.tag_name); refusing to install. $($_.Exception.Message)"
        }
        Write-Host "Verified the checksums.txt signature of $($release.tag_name) (key $signingKeyId)."
    }

    Write-Host "Downloading AEM $($release.tag_name) for windows/$architecture..."
    Invoke-WebRequest -Uri $archive.browser_download_url -OutFile $archivePath
    $checksumLine = Get-Content -LiteralPath $checksumsPath |
        Where-Object { $_ -match "^\s*[0-9a-fA-F]{64}\s+\*?$([regex]::Escape($archiveName))\s*$" } |
        Select-Object -First 1
    if (-not $checksumLine) { throw "No checksum found for $archiveName." }
    $expectedChecksum = [regex]::Match($checksumLine, '^[0-9a-fA-F]{64}').Value
    $actualChecksum = (Get-FileHash -Algorithm SHA256 -LiteralPath $archivePath).Hash
    if ($actualChecksum -ine $expectedChecksum) { throw "Checksum verification failed for $archiveName." }

    $unpackDirectory = Join-Path $temporaryDirectory 'unpacked'
    Expand-Archive -LiteralPath $archivePath -DestinationPath $unpackDirectory -Force
    $releasedBinary = Join-Path $unpackDirectory 'aem.exe'
    if (-not (Test-Path -LiteralPath $releasedBinary -PathType Leaf)) {
        throw 'Release archive did not contain aem.exe.'
    }
    Copy-Item -LiteralPath $releasedBinary -Destination $targetBinary -Force
}
finally {
    Remove-Item -LiteralPath $temporaryDirectory -Recurse -Force -ErrorAction SilentlyContinue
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

Write-Host "Installed AEM to $targetBinary."
Write-Host 'Open a new terminal to use the persistent environment variables.'

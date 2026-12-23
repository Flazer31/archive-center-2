$ErrorActionPreference = 'Stop'
# Accepts the same data option as the start files: -data X, --data X,
# -data=X, --data=X (and -Data X, as callers have always used). Other
# arguments, such as start options, are ignored here.
$Data = $null
$expectData = $false
foreach ($argument in $args) {
    $text = [string]$argument
    if ($expectData) { $Data = $text; $expectData = $false; continue }
    if ($text -in @('-data', '--data')) { $expectData = $true }
    elseif ($text -match '^--?data=(.*)$') { $Data = $Matches[1] }
}
if ($expectData) { throw '-data 값이 필요합니다.' }
# Common install root for both layouts: root\bin\stop.ps1 and
# root\versions\<version>\bin\stop.ps1.
$scriptParent = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$installRoot = $scriptParent
if ((Split-Path -Leaf (Split-Path -Parent $scriptParent)) -eq 'versions') {
    $installRoot = Split-Path -Parent (Split-Path -Parent $scriptParent)
}
if ($null -eq $Data) {
    $Data = & (Join-Path $PSScriptRoot 'ac2-updater.exe') data-path --root $installRoot
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
} elseif (-not [IO.Path]::IsPathRooted($Data)) {
    # The launcher anchors a relative -data at the install root (datapath.Resolve).
    $Data = Join-Path $installRoot $Data
}
$Data = [IO.Path]::GetFullPath([string]$Data)
$pidFile = Join-Path $Data 'backend.pid'
if (-not (Test-Path -LiteralPath $pidFile)) { Write-Host ('열린 AC2 시작 창이 없습니다. 데이터 폴더: ' + $Data); exit 0 }
$backendId = [int]([IO.File]::ReadAllText($pidFile).Trim())
# This install's backend runs from root\bin\ac2.exe or, in the versioned
# layout, root\versions\<version>\bin\ac2.exe. Nothing else is stopped.
function Test-InstallBackend([string]$Path) {
    if (-not $Path) { return $false }
    $full = [IO.Path]::GetFullPath($Path)
    if ([string]::Equals($full, [IO.Path]::GetFullPath((Join-Path $installRoot 'bin\ac2.exe')), [StringComparison]::OrdinalIgnoreCase)) { return $true }
    $versions = [IO.Path]::GetFullPath((Join-Path $installRoot 'versions')) + [IO.Path]::DirectorySeparatorChar
    if (-not $full.StartsWith($versions, [StringComparison]::OrdinalIgnoreCase)) { return $false }
    $parts = $full.Substring($versions.Length).Split([IO.Path]::DirectorySeparatorChar)
    return ($parts.Count -eq 3 -and $parts[0] -ne '' -and $parts[0] -ne '..' -and $parts[0] -ne '.' -and $parts[1] -ieq 'bin' -and $parts[2] -ieq 'ac2.exe')
}
$backend = Get-Process -Id $backendId -ErrorAction SilentlyContinue
if ($backend -and (Test-InstallBackend $backend.Path)) {
    # The owning launcher observes this exit and shuts down its DB via SQL.
    Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class AC2PackageStop {
    [DllImport("kernel32.dll", SetLastError=true)]
    public static extern bool TerminateProcess(IntPtr process, uint exitCode);
}
'@
    if (-not [AC2PackageStop]::TerminateProcess($backend.Handle, 0)) {
        throw [ComponentModel.Win32Exception]::new([Runtime.InteropServices.Marshal]::GetLastWin32Error())
    }
    Write-Host 'AC2를 종료합니다. 시작 창이 닫힐 때까지 기다려 주세요.'
} elseif ($backend) { throw '이 설치의 백엔드 프로세스가 아닙니다. 열린 시작 창에서 Ctrl+C로 종료해 주세요.' }

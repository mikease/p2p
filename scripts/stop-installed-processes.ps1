param([Parameter(Mandatory = $true)][string]$TargetDirectory)

$ErrorActionPreference = "Stop"
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw "Run this script as an administrator."
}

$target = [IO.Path]::GetFullPath($TargetDirectory).TrimEnd(
    [IO.Path]::DirectorySeparatorChar,
    [IO.Path]::AltDirectorySeparatorChar
)
if ((Split-Path $target -Leaf) -ne 'Virtual LAN') {
    throw "Refusing to stop processes for an unexpected directory: $target"
}
$prefix = $target + [IO.Path]::DirectorySeparatorChar
$names = @('virtual-lan.exe', 'desktop-service.exe', 'client.exe', 'virtual-lan-network-service.exe')
$matched = Get-CimInstance Win32_Process | Where-Object {
    $names -contains $_.Name -and
    -not [string]::IsNullOrWhiteSpace($_.ExecutablePath) -and
    $_.ExecutablePath.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)
}
foreach ($process in $matched) {
    Stop-Process -Id $process.ProcessId -Force -ErrorAction Stop
}
if ($matched) {
    Start-Sleep -Milliseconds 300
}
$remaining = Get-CimInstance Win32_Process | Where-Object {
    $names -contains $_.Name -and
    -not [string]::IsNullOrWhiteSpace($_.ExecutablePath) -and
    $_.ExecutablePath.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)
}
if ($remaining) {
    throw "Some Virtual LAN processes are still running from $target"
}

param(
    [switch]$RemoveLocalToken,
    [switch]$KeepRuntimeFiles
)

$ErrorActionPreference = "Stop"
$serviceName = "VirtualLANNetwork"
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw "Run this script as an administrator."
}
$service = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
if ($service) {
    if ($service.Status -ne 'Stopped') {
        Stop-Service -Name $serviceName -Force
        $service.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(15))
    }
    & sc.exe delete $serviceName | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "Unable to delete the Windows service."
    }
}
$runtimeDirectory = Join-Path $env:ProgramFiles 'Virtual LAN'
if (-not $KeepRuntimeFiles -and (Test-Path -LiteralPath $runtimeDirectory -PathType Container)) {
    $resolvedRuntime = [IO.Path]::GetFullPath($runtimeDirectory)
    $resolvedProgramFiles = [IO.Path]::GetFullPath($env:ProgramFiles)
    if ((Split-Path $resolvedRuntime -Leaf) -ne 'Virtual LAN' -or -not $resolvedRuntime.StartsWith($resolvedProgramFiles + [IO.Path]::DirectorySeparatorChar)) {
        throw "Refusing to delete an unexpected runtime directory: $resolvedRuntime"
    }
    Remove-Item -LiteralPath $resolvedRuntime -Recurse -Force
}
if ($RemoveLocalToken) {
    $tokenFile = Join-Path ([Environment]::GetFolderPath('ApplicationData')) 'virtual-lan\network-service.token'
    if (Test-Path -LiteralPath $tokenFile -PathType Leaf) {
        Remove-Item -LiteralPath $tokenFile -Force
    }
}
Write-Host "Legacy Virtual LAN Network Service was removed. Account, chat, and device data were preserved."

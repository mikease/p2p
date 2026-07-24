param([switch]$RemoveLocalToken)

$ErrorActionPreference = "Stop"
$serviceName = "VirtualLANNetwork"
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw "请右键使用管理员身份运行此脚本"
}
$service = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
if ($service) {
    if ($service.Status -ne 'Stopped') {
        Stop-Service -Name $serviceName -Force
        $service.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(15))
    }
    & sc.exe delete $serviceName | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "删除 Windows 服务失败"
    }
}
$runtimeDirectory = Join-Path $env:ProgramFiles 'Virtual LAN'
if (Test-Path -LiteralPath $runtimeDirectory -PathType Container) {
    $resolvedRuntime = [IO.Path]::GetFullPath($runtimeDirectory)
    $resolvedProgramFiles = [IO.Path]::GetFullPath($env:ProgramFiles)
    if ((Split-Path $resolvedRuntime -Leaf) -ne 'Virtual LAN' -or -not $resolvedRuntime.StartsWith($resolvedProgramFiles + [IO.Path]::DirectorySeparatorChar)) {
        throw "拒绝删除意外的运行目录：$resolvedRuntime"
    }
    Remove-Item -LiteralPath $resolvedRuntime -Recurse -Force
}
if ($RemoveLocalToken) {
    $tokenFile = Join-Path ([Environment]::GetFolderPath('ApplicationData')) 'virtual-lan\network-service.token'
    if (Test-Path -LiteralPath $tokenFile -PathType Leaf) {
        Remove-Item -LiteralPath $tokenFile -Force
    }
}
Write-Host "Virtual LAN Windows 后台网络服务已卸载。账号、聊天记录和设备身份均已保留。"

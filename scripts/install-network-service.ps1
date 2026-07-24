param(
    [string]$SourceDirectory = "",
    [string]$TargetDirectory = "",
    [string]$StateDirectory = ""
)

$ErrorActionPreference = "Stop"
$serviceName = "VirtualLANNetwork"
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw "请右键使用管理员身份运行此脚本"
}
if ([string]::IsNullOrWhiteSpace($SourceDirectory)) {
    $SourceDirectory = $PSScriptRoot
}
$SourceDirectory = [IO.Path]::GetFullPath($SourceDirectory)
if ([string]::IsNullOrWhiteSpace($TargetDirectory)) {
    $TargetDirectory = Join-Path $env:ProgramFiles 'Virtual LAN'
}
$TargetDirectory = [IO.Path]::GetFullPath($TargetDirectory)
if ([string]::IsNullOrWhiteSpace($StateDirectory)) {
    $StateDirectory = Join-Path ([Environment]::GetFolderPath('ApplicationData')) 'virtual-lan'
}
$StateDirectory = [IO.Path]::GetFullPath($StateDirectory)
New-Item -ItemType Directory -Force -Path $StateDirectory, $TargetDirectory | Out-Null

$runtimeNames = @('virtual-lan-network-service.exe', 'client.exe', 'wintun.dll')
foreach ($name in $runtimeNames) {
    $path = Join-Path $SourceDirectory $name
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) {
        throw "缺少后台服务运行文件：$path"
    }
}
$existing = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
if ($existing -and $existing.Status -ne 'Stopped') {
    Stop-Service -Name $serviceName -Force
    $existing.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(15))
}
foreach ($name in $runtimeNames) {
    Copy-Item -LiteralPath (Join-Path $SourceDirectory $name) -Destination (Join-Path $TargetDirectory $name) -Force
}
$serviceExecutable = Join-Path $TargetDirectory 'virtual-lan-network-service.exe'

$tokenFile = Join-Path $StateDirectory 'network-service.token'
if (-not (Test-Path -LiteralPath $tokenFile -PathType Leaf)) {
    $bytes = [byte[]]::new(32)
    [Security.Cryptography.RandomNumberGenerator]::Fill($bytes)
    $token = [Convert]::ToBase64String($bytes).TrimEnd('=').Replace('+','-').Replace('/','_')
    Set-Content -LiteralPath $tokenFile -Value $token -NoNewline -Encoding Ascii
}
$userSID = $identity.User.Value
& icacls.exe $tokenFile /inheritance:r /grant:r "*$userSID`:(R)" '*S-1-5-18:(R)' '*S-1-5-32-544:(R)' | Out-Null
if ($LASTEXITCODE -ne 0) {
    throw "无法设置后台服务令牌权限"
}

$binaryPath = '"{0}" -service -listen=127.0.0.1:47821 -state-dir="{1}" -token-file="{2}"' -f $serviceExecutable, $StateDirectory, $tokenFile
if ($existing) {
    & sc.exe config $serviceName binPath= $binaryPath start= auto | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "更新 Windows 服务失败"
    }
} else {
    New-Service -Name $serviceName -BinaryPathName $binaryPath -DisplayName 'Virtual LAN Network Service' -Description 'Maintains the Virtual LAN adapter and encrypted peer network.' -StartupType Automatic | Out-Null
}
& sc.exe failure $serviceName reset= 86400 actions= restart/3000/restart/10000/restart/30000 | Out-Null
Start-Service -Name $serviceName
(Get-Service -Name $serviceName).WaitForStatus('Running', [TimeSpan]::FromSeconds(15))
Write-Host "Virtual LAN Windows 后台网络服务已安装并启动。"
Write-Host "受保护运行目录：$TargetDirectory"
Write-Host "状态目录：$StateDirectory"

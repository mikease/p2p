param(
    [string]$SourceDirectory = "",
    [string]$TargetDirectory = "",
    [string]$StateDirectory = "",
    [switch]$StopOnly
)

$ErrorActionPreference = "Stop"
$serviceName = "VirtualLANNetwork"
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw "Run this script as an administrator."
}
$existing = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
if ($StopOnly) {
    if ($existing -and $existing.Status -ne 'Stopped') {
        Stop-Service -Name $serviceName -Force
        $existing.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(15))
    }
    exit 0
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
        throw "Required network service file is missing: $path"
    }
}
$sameRuntimeDirectory = $SourceDirectory.TrimEnd([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar).Equals(
    $TargetDirectory.TrimEnd([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar),
    [StringComparison]::OrdinalIgnoreCase
)
if ($existing -and $existing.Status -ne 'Stopped') {
    Stop-Service -Name $serviceName -Force
    $existing.WaitForStatus('Stopped', [TimeSpan]::FromSeconds(15))
}
if (-not $sameRuntimeDirectory) {
    foreach ($name in $runtimeNames) {
        Copy-Item -LiteralPath (Join-Path $SourceDirectory $name) -Destination (Join-Path $TargetDirectory $name) -Force
    }
}
$serviceExecutable = Join-Path $TargetDirectory 'virtual-lan-network-service.exe'

$tokenFile = Join-Path $StateDirectory 'network-service.token'
if (-not (Test-Path -LiteralPath $tokenFile -PathType Leaf)) {
    $bytes = [byte[]]::new(32)
    $random = [Security.Cryptography.RandomNumberGenerator]::Create()
    try {
        $random.GetBytes($bytes)
    } finally {
        $random.Dispose()
    }
    $token = [Convert]::ToBase64String($bytes).TrimEnd('=').Replace('+','-').Replace('/','_')
    Set-Content -LiteralPath $tokenFile -Value $token -NoNewline -Encoding Ascii
}
$token = (Get-Content -LiteralPath $tokenFile -Raw -Encoding Ascii).Trim()
if ($token.Length -lt 32 -or $token.Contains("`r") -or $token.Contains("`n")) {
    throw "The network service token is invalid: $tokenFile"
}
$userSID = $identity.User.Value
& icacls.exe $tokenFile /inheritance:r /grant:r "*$userSID`:(R)" '*S-1-5-18:(R)' '*S-1-5-32-544:(R)' | Out-Null
if ($LASTEXITCODE -ne 0) {
    throw "Unable to secure the network service token."
}

$binaryPath = '"{0}" -service -listen=127.0.0.1:47821 -state-dir="{1}" -token-file="{2}"' -f $serviceExecutable, $StateDirectory, $tokenFile
$createdService = $null -eq $existing
if ($existing) {
    & sc.exe config $serviceName binPath= $binaryPath start= auto | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "Unable to update the Windows service."
    }
} else {
    New-Service -Name $serviceName -BinaryPathName $binaryPath -DisplayName 'Virtual LAN Network Service' -Description 'Maintains the Virtual LAN adapter and encrypted peer network.' -StartupType Automatic | Out-Null
}
try {
    & sc.exe failure $serviceName reset= 86400 actions= restart/3000/restart/10000/restart/30000 | Out-Null
    if ($LASTEXITCODE -ne 0) {
        throw "Unable to configure Windows service recovery."
    }
    Start-Service -Name $serviceName
    (Get-Service -Name $serviceName).WaitForStatus('Running', [TimeSpan]::FromSeconds(15))
    $headers = @{ Authorization = "Bearer $token" }
    $healthy = $false
    for ($attempt = 0; $attempt -lt 20; $attempt++) {
        try {
            $health = Invoke-RestMethod -Uri 'http://127.0.0.1:47821/healthz' -Headers $headers -TimeoutSec 2
            if ($health.status -eq 'ok' -and $health.service -eq $serviceName) {
                $healthy = $true
                break
            }
        } catch {
            Start-Sleep -Milliseconds 250
        }
    }
    if (-not $healthy) {
        throw "Virtual LAN Network Service started but its authenticated health check failed. See $StateDirectory\network-service.log"
    }
    $runningService = Get-Service -Name $serviceName -ErrorAction Stop
    if ($runningService.Status -ne 'Running') {
        throw "Virtual LAN Network Service stopped during its health check. See $StateDirectory\network-service.log"
    }
} catch {
    if ($createdService) {
        $failedService = Get-Service -Name $serviceName -ErrorAction SilentlyContinue
        if ($failedService -and $failedService.Status -ne 'Stopped') {
            Stop-Service -Name $serviceName -Force -ErrorAction SilentlyContinue
        }
        if ($failedService) {
            & sc.exe delete $serviceName | Out-Null
        }
    }
    throw
}
Write-Host "Virtual LAN Network Service is installed and running."
Write-Host "Protected runtime directory: $TargetDirectory"
Write-Host "State directory: $StateDirectory"

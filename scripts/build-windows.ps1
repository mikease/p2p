param(
    [string]$OutputRoot = ""
)

$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($OutputRoot)) {
    $OutputRoot = Join-Path $repoRoot "bin\release"
} elseif (-not [System.IO.Path]::IsPathRooted($OutputRoot)) {
    $OutputRoot = Join-Path $repoRoot $OutputRoot
}

$go = (Get-Command go -ErrorAction Stop).Source
$wintunSource = Join-Path $repoRoot "third_party\wintun\wintun.dll"
& (Join-Path $PSScriptRoot "validate-wintun.ps1") -Path $wintunSource
$clientOutput = Join-Path $OutputRoot "virtual-lan-windows-amd64"
$serverOutput = Join-Path $OutputRoot "virtual-lan-server-windows-amd64"
New-Item -ItemType Directory -Force -Path $clientOutput, $serverOutput | Out-Null

Push-Location $repoRoot
try {
    $env:CGO_ENABLED = "0"
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"

    & $go build -trimpath -ldflags="-s -w -H=windowsgui" -o (Join-Path $clientOutput "desktop.exe") ./cmd/desktop
    & $go build -trimpath -ldflags="-s -w" -o (Join-Path $clientOutput "client.exe") ./cmd/client
    & $go build -trimpath -ldflags="-s -w -H=windowsgui" -o (Join-Path $clientOutput "virtual-lan-network-service.exe") ./cmd/network-service
    Copy-Item -Force $wintunSource (Join-Path $clientOutput "wintun.dll")
    & (Join-Path $PSScriptRoot "validate-wintun.ps1") -Path (Join-Path $clientOutput "wintun.dll")
    Copy-Item -Force .\packaging\windows\START-HERE.txt (Join-Path $clientOutput "START-HERE.txt")
    Copy-Item -Force .\scripts\install-network-service.ps1 (Join-Path $clientOutput "install-network-service.ps1")
    Copy-Item -Force .\scripts\uninstall-network-service.ps1 (Join-Path $clientOutput "uninstall-network-service.ps1")

    & $go build -trimpath -ldflags="-s -w" -o (Join-Path $serverOutput "coordinator.exe") ./cmd/coordinator
    & $go build -trimpath -ldflags="-s -w" -o (Join-Path $serverOutput "stun-server.exe") ./cmd/stun-server
    & $go build -trimpath -ldflags="-s -w" -o (Join-Path $serverOutput "relay-server.exe") ./cmd/relay-server
    Copy-Item -Force .\packaging\server\START-SERVER.txt (Join-Path $serverOutput "START-SERVER.txt")
} finally {
    Pop-Location
}

Write-Host "Windows 客户端发布包：$clientOutput"
Write-Host "Windows 服务端发布包：$serverOutput"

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
$wails = Join-Path $repoRoot "bin\tools\wails.exe"
if (-not (Test-Path -LiteralPath $wails)) {
    $wails = (Get-Command wails -ErrorAction Stop).Source
}

& (Join-Path $PSScriptRoot "build-windows.ps1") -OutputRoot $OutputRoot

$wailsProject = Join-Path $repoRoot "cmd\wails-desktop"
Push-Location $wailsProject
try {
    & $wails build -clean -platform windows/amd64
    if ($LASTEXITCODE -ne 0) {
        throw "Wails Windows build failed with exit code $LASTEXITCODE"
    }
} finally {
    Pop-Location
}

$legacyClient = Join-Path $OutputRoot "virtual-lan-windows-amd64"
$desktopOutput = Join-Path $OutputRoot "virtual-lan-wails-windows-amd64"
New-Item -ItemType Directory -Force -Path $desktopOutput | Out-Null
Copy-Item -Force (Join-Path $wailsProject "build\bin\virtual-lan.exe") (Join-Path $desktopOutput "virtual-lan.exe")
Copy-Item -Force (Join-Path $legacyClient "desktop.exe") (Join-Path $desktopOutput "desktop-service.exe")
Copy-Item -Force (Join-Path $legacyClient "client.exe") (Join-Path $desktopOutput "client.exe")
Copy-Item -Force (Join-Path $legacyClient "virtual-lan-network-service.exe") (Join-Path $desktopOutput "virtual-lan-network-service.exe")
Copy-Item -Force (Join-Path $legacyClient "wintun.dll") (Join-Path $desktopOutput "wintun.dll")
Copy-Item -Force (Join-Path $legacyClient "START-HERE.txt") (Join-Path $desktopOutput "START-HERE.txt")
Copy-Item -Force (Join-Path $legacyClient "install-network-service.ps1") (Join-Path $desktopOutput "install-network-service.ps1")
Copy-Item -Force (Join-Path $legacyClient "uninstall-network-service.ps1") (Join-Path $desktopOutput "uninstall-network-service.ps1")

Write-Host "Wails Windows 客户端发布包：$desktopOutput"

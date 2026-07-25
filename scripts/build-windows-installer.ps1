param(
    [string]$PayloadDirectory = "bin\release-fixed-20260725-r5\virtual-lan-wails-windows-amd64",
    [string]$OutputDirectory = "bin\installer-fixed-20260725-r5"
)

$ErrorActionPreference = "Stop"
$repoRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot ".."))
$payloadSource = [IO.Path]::GetFullPath((Join-Path $repoRoot $PayloadDirectory))
$outputRoot = [IO.Path]::GetFullPath((Join-Path $repoRoot $OutputDirectory))
$wailsRoot = Join-Path $repoRoot "cmd\wails-desktop"
$stagingRoot = Join-Path $wailsRoot "build\windows\installer\payload"
$installerProject = Join-Path $wailsRoot "build\windows\installer\project.nsi"
$repoPrefix = $repoRoot.TrimEnd([IO.Path]::DirectorySeparatorChar) + [IO.Path]::DirectorySeparatorChar

foreach ($path in @($payloadSource, $outputRoot, $stagingRoot)) {
    if (-not $path.StartsWith($repoPrefix, [StringComparison]::OrdinalIgnoreCase)) {
        throw "Path escaped the repository: $path"
    }
}
if (-not (Test-Path -LiteralPath $payloadSource -PathType Container)) {
    throw "Windows release directory was not found: $payloadSource"
}

$scriptSources = @(
    (Join-Path $PSScriptRoot "install-network-service.ps1"),
    (Join-Path $PSScriptRoot "uninstall-network-service.ps1"),
    (Join-Path $PSScriptRoot "stop-installed-processes.ps1")
)
foreach ($scriptSource in $scriptSources) {
    $tokens = $null
    $parseErrors = $null
    [System.Management.Automation.Language.Parser]::ParseFile($scriptSource, [ref]$tokens, [ref]$parseErrors) | Out-Null
    if ($parseErrors.Count) {
        throw "PowerShell syntax check failed for $scriptSource`: $($parseErrors[0].Message)"
    }
}
$installerSource = Get-Content -LiteralPath $installerProject -Raw -Encoding UTF8
foreach ($unsafePattern in @('MUI_FINISHPAGE_RUN', 'MUI_PAGE_DIRECTORY', 'taskkill.exe')) {
    if ($installerSource.Contains($unsafePattern)) {
        throw "Unsafe installer pattern is not allowed: $unsafePattern"
    }
}
foreach ($requiredPattern in @('InstallDir "$PROGRAMFILES64\Virtual LAN"', 'stop-installed-processes.ps1')) {
    if (-not $installerSource.Contains($requiredPattern)) {
        throw "Required installer safeguard is missing: $requiredPattern"
    }
}

$payloadFiles = @(
    "client.exe",
    "desktop-service.exe",
    "virtual-lan-network-service.exe",
    "wintun.dll",
    "START-HERE.txt"
)
foreach ($name in $payloadFiles) {
    if (-not (Test-Path -LiteralPath (Join-Path $payloadSource $name) -PathType Leaf)) {
        throw "Installer payload is missing: $name"
    }
}

if (Test-Path -LiteralPath $stagingRoot) {
    if ((Split-Path $stagingRoot -Leaf) -ne "payload") {
        throw "Refusing to clean an unexpected staging directory: $stagingRoot"
    }
    Remove-Item -LiteralPath $stagingRoot -Recurse -Force
}
New-Item -ItemType Directory -Force -Path $stagingRoot, $outputRoot | Out-Null
foreach ($name in $payloadFiles) {
    Copy-Item -LiteralPath (Join-Path $payloadSource $name) -Destination (Join-Path $stagingRoot $name)
}
Copy-Item -LiteralPath (Join-Path $PSScriptRoot "install-network-service.ps1") -Destination $stagingRoot
Copy-Item -LiteralPath (Join-Path $PSScriptRoot "uninstall-network-service.ps1") -Destination $stagingRoot
Copy-Item -LiteralPath (Join-Path $PSScriptRoot "stop-installed-processes.ps1") -Destination $stagingRoot

$goDirectory = Join-Path $repoRoot ".tmp-go2\go\bin"
$nsisDirectory = "C:\Program Files (x86)\NSIS"
$env:PATH = "$goDirectory;$nsisDirectory;C:\Program Files\nodejs;$env:PATH"
$env:GOSUMDB = "sum.golang.org"
$env:GOTOOLCHAIN = "auto"
$wails = Join-Path $repoRoot "bin\tools\wails.exe"
$wailsTools = Join-Path $wailsRoot "build\windows\installer\wails_tools.nsh"
if (-not (Test-Path -LiteralPath $wails -PathType Leaf)) {
    throw "Wails compiler was not found: $wails"
}
if (-not (Get-Command makensis.exe -ErrorAction SilentlyContinue)) {
    throw "NSIS makensis.exe was not found."
}

$wailsToolsBackup = [IO.File]::ReadAllBytes($wailsTools)
Push-Location $wailsRoot
try {
    & $wails build -clean -nsis -platform windows/amd64 -installscope machine
    if ($LASTEXITCODE -ne 0) {
        throw "Wails NSIS build failed: $LASTEXITCODE"
    }
} finally {
    Pop-Location
    [IO.File]::WriteAllBytes($wailsTools, $wailsToolsBackup)
}

$builtInstaller = Join-Path $wailsRoot "build\bin\Virtual-LAN-1.0.2-windows-amd64-setup.exe"
if (-not (Test-Path -LiteralPath $builtInstaller -PathType Leaf)) {
    throw "Installer output was not found after build: $builtInstaller"
}
$destination = Join-Path $outputRoot (Split-Path $builtInstaller -Leaf)
Copy-Item -LiteralPath $builtInstaller -Destination $destination -Force
$hash = Get-FileHash -Algorithm SHA256 -LiteralPath $destination
Write-Host "Installer: $destination"
Write-Host "SHA-256: $($hash.Hash)"

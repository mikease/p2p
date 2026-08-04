param(
    [string]$PayloadDirectory = "bin\release-1.2.0\virtual-lan-wails-windows-amd64",
    [string]$OutputDirectory = "bin\installer-1.2.0",
    [switch]$RequireSignature,
    [string]$CertificateThumbprint = "",
    [string]$PfxPath = "",
    [string]$TimestampServer = "http://timestamp.digicert.com",
    [string]$UpdatePrivateKeyPath = "",
    [string]$ReleaseBaseUrl = "https://github.com/mikease/p2p/releases/download/v1.2.0"
)

$ErrorActionPreference = "Stop"
$repoRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot ".."))
$payloadSource = [IO.Path]::GetFullPath((Join-Path $repoRoot $PayloadDirectory))
$outputRoot = [IO.Path]::GetFullPath((Join-Path $repoRoot $OutputDirectory))
$wailsRoot = Join-Path $repoRoot "cmd\wails-desktop"
$stagingRoot = Join-Path $wailsRoot "build\windows\installer\payload"
$installerProject = Join-Path $wailsRoot "build\windows\installer\project.nsi"
$wailsConfigPath = Join-Path $wailsRoot "wails.json"
$repoPrefix = $repoRoot.TrimEnd([IO.Path]::DirectorySeparatorChar) + [IO.Path]::DirectorySeparatorChar
$signingRequested = -not [string]::IsNullOrWhiteSpace($CertificateThumbprint) -or -not [string]::IsNullOrWhiteSpace($PfxPath)
if ($RequireSignature -and -not $signingRequested) {
    throw "A production installer requires -CertificateThumbprint or -PfxPath. Unsigned output is allowed only when -RequireSignature is omitted."
}
if (-not [string]::IsNullOrWhiteSpace($UpdatePrivateKeyPath) -and -not $signingRequested) {
    throw "Refusing to publish an update manifest for an unsigned installer."
}

foreach ($path in @($payloadSource, $outputRoot, $stagingRoot)) {
    if (-not $path.StartsWith($repoPrefix, [StringComparison]::OrdinalIgnoreCase)) {
        throw "Path escaped the repository: $path"
    }
}
if (-not (Test-Path -LiteralPath $payloadSource -PathType Container)) {
    throw "Windows release directory was not found: $payloadSource"
}

$scriptSources = @(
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
$versionMatch = [regex]::Match($installerSource, '!define INFO_PRODUCTVERSION "([0-9]+\.[0-9]+\.[0-9]+)"')
if (-not $versionMatch.Success) {
    throw "Installer product version was not found in $installerProject"
}
$productVersion = $versionMatch.Groups[1].Value
$wailsConfig = Get-Content -LiteralPath $wailsConfigPath -Raw -Encoding UTF8 | ConvertFrom-Json
if ($wailsConfig.info.productVersion -ne $productVersion) {
    throw "Wails product version $($wailsConfig.info.productVersion) does not match installer version $productVersion"
}
foreach ($unsafePattern in @('MUI_FINISHPAGE_RUN', 'MUI_PAGE_DIRECTORY', 'taskkill.exe')) {
    if ($installerSource.Contains($unsafePattern)) {
        throw "Unsafe installer pattern is not allowed: $unsafePattern"
    }
}
foreach ($requiredPattern in @('InstallDir "$PROGRAMFILES64\Virtual LAN"', 'stop-installed-processes.ps1', 'uninstall-network-service.ps1')) {
    if (-not $installerSource.Contains($requiredPattern)) {
        throw "Required installer safeguard is missing: $requiredPattern"
    }
}

$payloadFiles = @(
    "client.exe",
    "desktop-service.exe",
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
Copy-Item -LiteralPath (Join-Path $PSScriptRoot "uninstall-network-service.ps1") -Destination $stagingRoot
Copy-Item -LiteralPath (Join-Path $PSScriptRoot "stop-installed-processes.ps1") -Destination $stagingRoot

$goCommand = Get-Command go -ErrorAction Stop
$nodeCommand = Get-Command node -ErrorAction Stop
$goDirectory = Split-Path $goCommand.Source -Parent
$nodeDirectory = Split-Path $nodeCommand.Source -Parent
$nsisDirectory = "C:\Program Files (x86)\NSIS"
$env:PATH = "$goDirectory;$nsisDirectory;$nodeDirectory;$env:PATH"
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

$preparedWebViewBootstrapper = Join-Path (Split-Path $installerProject -Parent) "tmp\MicrosoftEdgeWebview2Setup.exe"
if (Test-Path -LiteralPath $preparedWebViewBootstrapper -PathType Leaf) {
    # A previous dependency-cache copy can inherit the module's read-only bit.
    # Remove only this exact generated file before Wails materializes a fresh one.
    (Get-Item -LiteralPath $preparedWebViewBootstrapper).IsReadOnly = $false
    Remove-Item -LiteralPath $preparedWebViewBootstrapper -Force
}

Push-Location $wailsRoot
try {
    # First let Wails resolve its generated NSIS macros and bootstrapper. This
    # creates a preliminary unsigned installer; after optional payload signing
    # we compile project.nsi again and only publish the second installer.
    & $wails build -clean -nsis -platform windows/amd64 -installscope machine
    if ($LASTEXITCODE -ne 0) {
        throw "Wails NSIS preparation build failed: $LASTEXITCODE"
    }
} finally {
    Pop-Location
}

$builtApplication = Join-Path $wailsRoot "build\bin\virtual-lan.exe"
if (-not (Test-Path -LiteralPath $builtApplication -PathType Leaf)) {
    throw "Wails application output was not found: $builtApplication"
}

# A regular Wails application build does not materialize the NSIS WebView2
# bootstrapper. Reuse the exact Microsoft-signed bootstrapper embedded in the
# pinned Wails module so we can sign payload binaries before compiling NSIS.
Push-Location $wailsRoot
try {
    $wailsModuleRoot = (& $goCommand.Source list -m -f '{{.Dir}}' github.com/wailsapp/wails/v2).Trim()
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($wailsModuleRoot)) {
        throw "Unable to locate the pinned Wails module."
    }
} finally {
    Pop-Location
}
$webViewBootstrapper = Join-Path $wailsModuleRoot "internal\webview2runtime\MicrosoftEdgeWebview2Setup.exe"
if (-not (Test-Path -LiteralPath $webViewBootstrapper -PathType Leaf)) {
    throw "Wails WebView2 bootstrapper was not found: $webViewBootstrapper"
}
$webViewSignature = Get-AuthenticodeSignature -LiteralPath $webViewBootstrapper
if ($webViewSignature.Status -ne [System.Management.Automation.SignatureStatus]::Valid -or
    $webViewSignature.SignerCertificate.Subject -notlike '*Microsoft Corporation*') {
    throw "The embedded WebView2 bootstrapper does not have a valid Microsoft Authenticode signature."
}
if (-not (Test-Path -LiteralPath $preparedWebViewBootstrapper -PathType Leaf)) {
    throw "Wails did not prepare the NSIS WebView2 bootstrapper."
}
if ((Get-FileHash -Algorithm SHA256 -LiteralPath $preparedWebViewBootstrapper).Hash -ne
    (Get-FileHash -Algorithm SHA256 -LiteralPath $webViewBootstrapper).Hash) {
    throw "Prepared WebView2 bootstrapper differs from the pinned Wails dependency."
}

if ($signingRequested) {
    $signArguments = @{
        Files = @(
            $builtApplication,
            (Join-Path $stagingRoot "client.exe"),
            (Join-Path $stagingRoot "desktop-service.exe")
        )
        TimestampServer = $TimestampServer
    }
    if (-not [string]::IsNullOrWhiteSpace($CertificateThumbprint)) {
        $signArguments.CertificateThumbprint = $CertificateThumbprint
    } else {
        $signArguments.PfxPath = $PfxPath
    }
    & (Join-Path $PSScriptRoot "sign-windows-artifacts.ps1") @signArguments
}

Push-Location (Split-Path $installerProject -Parent)
try {
    & makensis.exe "/DARG_WAILS_AMD64_BINARY=$builtApplication" "/DWAILS_INSTALL_SCOPE=machine" $installerProject
    if ($LASTEXITCODE -ne 0) {
        throw "NSIS build failed: $LASTEXITCODE"
    }
} finally {
    Pop-Location
}

$builtInstaller = Join-Path $wailsRoot "build\bin\Virtual-LAN-$productVersion-windows-amd64-setup.exe"
if (-not (Test-Path -LiteralPath $builtInstaller -PathType Leaf)) {
    throw "Installer output was not found after build: $builtInstaller"
}
$destination = Join-Path $outputRoot (Split-Path $builtInstaller -Leaf)
Copy-Item -LiteralPath $builtInstaller -Destination $destination -Force
if ($signingRequested) {
    $installerSignArguments = @{ Files = @($destination); TimestampServer = $TimestampServer }
    if (-not [string]::IsNullOrWhiteSpace($CertificateThumbprint)) {
        $installerSignArguments.CertificateThumbprint = $CertificateThumbprint
    } else {
        $installerSignArguments.PfxPath = $PfxPath
    }
    & (Join-Path $PSScriptRoot "sign-windows-artifacts.ps1") @installerSignArguments
}
$hash = Get-FileHash -Algorithm SHA256 -LiteralPath $destination
Write-Host "Installer: $destination"
Write-Host "SHA-256: $($hash.Hash)"

$portableName = "Virtual-LAN-$productVersion-windows-amd64-portable"
$portableRoot = Join-Path $outputRoot $portableName
$portableZip = Join-Path $outputRoot "$portableName.zip"
if (Test-Path -LiteralPath $portableRoot) {
    Remove-Item -LiteralPath $portableRoot -Recurse -Force
}
if (Test-Path -LiteralPath $portableZip) {
    Remove-Item -LiteralPath $portableZip -Force
}
New-Item -ItemType Directory -Force -Path $portableRoot | Out-Null
foreach ($name in @("virtual-lan.exe") + $payloadFiles) {
    $source = if ($name -eq "virtual-lan.exe") { $builtApplication } else { Join-Path $stagingRoot $name }
    if (-not (Test-Path -LiteralPath $source -PathType Leaf)) {
        throw "Portable package is missing: $name"
    }
    Copy-Item -LiteralPath $source -Destination (Join-Path $portableRoot $name)
}
Compress-Archive -Path (Join-Path $portableRoot "*") -DestinationPath $portableZip -CompressionLevel Optimal
$portableHash = Get-FileHash -Algorithm SHA256 -LiteralPath $portableZip
Write-Host "Portable ZIP: $portableZip"
Write-Host "SHA-256: $($portableHash.Hash)"

if (-not [string]::IsNullOrWhiteSpace($UpdatePrivateKeyPath)) {
    $signature = Get-AuthenticodeSignature -LiteralPath $destination
    if ($signature.Status -ne [System.Management.Automation.SignatureStatus]::Valid) {
        throw "Refusing to generate an update manifest because Authenticode verification failed."
    }
    $manifestPath = Join-Path $outputRoot "update-manifest.json"
    $downloadUrl = $ReleaseBaseUrl.TrimEnd('/') + '/' + [Uri]::EscapeDataString((Split-Path $destination -Leaf))
    Push-Location $repoRoot
    try {
        & $goCommand.Source run .\cmd\update-manifest -private-key $UpdatePrivateKeyPath -installer $destination -version $productVersion -url $downloadUrl -output $manifestPath
        if ($LASTEXITCODE -ne 0) {
            throw "Signed update manifest generation failed: $LASTEXITCODE"
        }
    } finally {
        Pop-Location
    }
}

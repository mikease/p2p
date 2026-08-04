param(
    [Parameter(Mandatory = $true)]
    [string[]]$Files,
    [string]$CertificateThumbprint = "",
    [string]$PfxPath = "",
    [string]$TimestampServer = "http://timestamp.digicert.com"
)

$ErrorActionPreference = "Stop"

if ([string]::IsNullOrWhiteSpace($CertificateThumbprint) -eq [string]::IsNullOrWhiteSpace($PfxPath)) {
    throw "Specify exactly one of -CertificateThumbprint or -PfxPath."
}

$certificate = $null
if (-not [string]::IsNullOrWhiteSpace($CertificateThumbprint)) {
    $normalizedThumbprint = $CertificateThumbprint.Replace(" ", "").ToUpperInvariant()
    $certificate = Get-ChildItem Cert:\CurrentUser\My, Cert:\LocalMachine\My -CodeSigningCert |
        Where-Object { $_.Thumbprint -eq $normalizedThumbprint } |
        Select-Object -First 1
    if ($null -eq $certificate) {
        throw "Code-signing certificate was not found: $normalizedThumbprint"
    }
} else {
    $resolvedPfx = [IO.Path]::GetFullPath($PfxPath)
    if (-not (Test-Path -LiteralPath $resolvedPfx -PathType Leaf)) {
        throw "PFX file was not found: $resolvedPfx"
    }
    $passwordText = $env:VIRTUAL_LAN_SIGNING_PFX_PASSWORD
    if ([string]::IsNullOrEmpty($passwordText)) {
        throw "VIRTUAL_LAN_SIGNING_PFX_PASSWORD is required when -PfxPath is used."
    }
    $flags = [Security.Cryptography.X509Certificates.X509KeyStorageFlags]::EphemeralKeySet -bor
        [Security.Cryptography.X509Certificates.X509KeyStorageFlags]::Exportable
    $certificate = [Security.Cryptography.X509Certificates.X509Certificate2]::new($resolvedPfx, $passwordText, $flags)
}

if (-not $certificate.HasPrivateKey) {
    throw "The selected certificate has no private key."
}
if ($certificate.NotAfter.ToUniversalTime() -le [DateTime]::UtcNow) {
    throw "The selected code-signing certificate has expired."
}
$codeSigningOID = "1.3.6.1.5.5.7.3.3"
$hasCodeSigningUsage = $false
foreach ($extension in $certificate.Extensions) {
    if ($extension -is [Security.Cryptography.X509Certificates.X509EnhancedKeyUsageExtension]) {
        foreach ($usage in $extension.EnhancedKeyUsages) {
            if ($usage.Value -eq $codeSigningOID) { $hasCodeSigningUsage = $true }
        }
    }
}
if (-not $hasCodeSigningUsage) {
    throw "The selected certificate is not valid for Authenticode code signing."
}

foreach ($file in $Files) {
    $resolved = [IO.Path]::GetFullPath($file)
    if (-not (Test-Path -LiteralPath $resolved -PathType Leaf)) {
        throw "Signing target was not found: $resolved"
    }
    $result = Set-AuthenticodeSignature -LiteralPath $resolved -Certificate $certificate -HashAlgorithm SHA256 -TimestampServer $TimestampServer
    if ($result.Status -ne [System.Management.Automation.SignatureStatus]::Valid) {
        throw "Authenticode signing failed for $resolved`: $($result.StatusMessage)"
    }
    $verified = Get-AuthenticodeSignature -LiteralPath $resolved
    if ($verified.Status -ne [System.Management.Automation.SignatureStatus]::Valid -or $verified.SignerCertificate.Thumbprint -ne $certificate.Thumbprint) {
        throw "Authenticode verification failed after signing: $resolved"
    }
    Write-Host "Signed: $resolved"
}

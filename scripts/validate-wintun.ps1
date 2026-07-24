param(
    [Parameter(Mandatory = $true)]
    [string]$Path
)

$ErrorActionPreference = "Stop"
$absolute = [System.IO.Path]::GetFullPath($Path)
$stream = [System.IO.File]::OpenRead($absolute)
$reader = [System.IO.BinaryReader]::new($stream)
try {
    if ($reader.ReadUInt16() -ne 0x5A4D) {
        throw "Wintun DLL is not a PE file: $absolute"
    }
    $stream.Position = 0x3C
    $peOffset = $reader.ReadInt32()
    if ($peOffset -lt 0x40 -or $peOffset -gt ($stream.Length - 6)) {
        throw "Wintun DLL has an invalid PE header: $absolute"
    }
    $stream.Position = $peOffset
    if ($reader.ReadUInt32() -ne 0x00004550) {
        throw "Wintun DLL has an invalid PE signature: $absolute"
    }
    $machine = $reader.ReadUInt16()
    if ($machine -ne 0x8664) {
        throw ("Wintun DLL architecture mismatch: expected Windows amd64 (0x8664), got 0x{0:X4}: {1}" -f $machine, $absolute)
    }
} finally {
    $reader.Dispose()
    $stream.Dispose()
}

$signature = Get-AuthenticodeSignature -LiteralPath $absolute
if ($signature.Status -ne [System.Management.Automation.SignatureStatus]::Valid) {
    throw "Wintun DLL signature is not valid ($($signature.Status)): $absolute"
}

[CmdletBinding()]
param(
    [string]$GoExecutable = "go",
    [string]$OutputPath = "",
    [ValidatePattern('^[1-9][0-9]*s$')]
    [string]$ScenarioDuration = "10s"
)

$ErrorActionPreference = "Stop"
$repoRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot ".."))
if ([string]::IsNullOrWhiteSpace($OutputPath)) {
    $OutputPath = Join-Path $repoRoot "bin\test-results\nat-test-loopback.json"
}
$OutputPath = [System.IO.Path]::GetFullPath($OutputPath)
$tempRoot = [System.IO.Path]::GetFullPath((Join-Path ([System.IO.Path]::GetTempPath()) ("virtual-lan-nat-smoke-" + [guid]::NewGuid().ToString("N"))))
$expectedPrefix = [System.IO.Path]::GetFullPath([System.IO.Path]::GetTempPath()) + "virtual-lan-nat-smoke-"
if (-not $tempRoot.StartsWith($expectedPrefix, [System.StringComparison]::OrdinalIgnoreCase)) {
    throw "Unsafe temporary directory: $tempRoot"
}

New-Item -ItemType Directory -Path $tempRoot -Force | Out-Null
New-Item -ItemType Directory -Path ([System.IO.Path]::GetDirectoryName($OutputPath)) -Force | Out-Null
$processes = [System.Collections.Generic.List[System.Diagnostics.Process]]::new()

function Get-FreeTcpPort {
    $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    try { return ([System.Net.IPEndPoint]$listener.LocalEndpoint).Port } finally { $listener.Stop() }
}

function Get-FreeUdpPort {
    $socket = [System.Net.Sockets.UdpClient]::new(0)
    try { return ([System.Net.IPEndPoint]$socket.Client.LocalEndPoint).Port } finally { $socket.Dispose() }
}

function Start-TestProcess([string]$FilePath, [string[]]$ArgumentList, [string]$Name) {
    $stdout = Join-Path $tempRoot "$Name.stdout.log"
    $stderr = Join-Path $tempRoot "$Name.stderr.log"
    $process = Start-Process -FilePath $FilePath -ArgumentList $ArgumentList -PassThru -WindowStyle Hidden -RedirectStandardOutput $stdout -RedirectStandardError $stderr
    $processes.Add($process)
    return $process
}

try {
    $binDir = Join-Path $tempRoot "bin"
    New-Item -ItemType Directory -Path $binDir | Out-Null
    $targets = @{
        "client.exe" = "./cmd/client"
        "coordinator.exe" = "./cmd/coordinator"
        "relay-server.exe" = "./cmd/relay-server"
        "nat-test-hub.exe" = "./cmd/nat-test-hub"
        "nat-test-agent.exe" = "./cmd/nat-test-agent"
    }
    foreach ($entry in $targets.GetEnumerator()) {
        & $GoExecutable build -trimpath -o (Join-Path $binDir $entry.Key) $entry.Value
        if ($LASTEXITCODE -ne 0) { throw "Build failed for $($entry.Value)" }
    }

    $hubToken = ([guid]::NewGuid().ToString("N") + [guid]::NewGuid().ToString("N"))
    $deploymentToken = ([guid]::NewGuid().ToString("N") + [guid]::NewGuid().ToString("N"))
    $hubTokenPath = Join-Path $tempRoot "hub-token.txt"
    $deploymentTokenPath = Join-Path $tempRoot "deployment-token.txt"
    [System.IO.File]::WriteAllText($hubTokenPath, $hubToken)
    [System.IO.File]::WriteAllText($deploymentTokenPath, $deploymentToken)

    $coordinatorPort = Get-FreeTcpPort
    $hubPort = Get-FreeTcpPort
    $relayPort = Get-FreeUdpPort
    $coordinatorURL = "http://127.0.0.1:$coordinatorPort"
    $hubURL = "http://127.0.0.1:$hubPort"
    $relayAddress = "127.0.0.1:$relayPort"

    Start-TestProcess (Join-Path $binDir "coordinator.exe") @(
        "-listen=127.0.0.1:$coordinatorPort", "-token=$deploymentToken", "-network-policy=all",
        "-social-state=$(Join-Path $tempRoot 'social.json')", "-lease-state=$(Join-Path $tempRoot 'leases.json')",
        "-audit-log=$(Join-Path $tempRoot 'audit.jsonl')"
    ) "coordinator" | Out-Null
    Start-TestProcess (Join-Path $binDir "relay-server.exe") @(
        "-listen=127.0.0.1:$relayPort", "-http-listen=127.0.0.1:0", "-token=$deploymentToken"
    ) "relay" | Out-Null
    $hub = Start-TestProcess (Join-Path $binDir "nat-test-hub.exe") @(
        "-listen=127.0.0.1:$hubPort", "-agents=alice,bob", "-token-file=$hubTokenPath",
        "-scenario-duration=$ScenarioDuration", "-run-timeout=75s", "-report=$OutputPath"
    ) "hub"
    Start-Sleep -Milliseconds 700

    foreach ($agentID in @("alice", "bob")) {
        $agentDir = Join-Path $tempRoot $agentID
        New-Item -ItemType Directory -Path $agentDir | Out-Null
        $config = @{
            hub_url = $hubURL
            agent_id = $agentID
            hub_token_file = $hubTokenPath
            client_path = (Join-Path $binDir "client.exe")
            coordinator = $coordinatorURL
            room = "mesh-global"
            name = $agentID
            state_file = (Join-Path $agentDir "identity.json")
            stun = ""
            relay = $relayAddress
            deployment_token_file = $deploymentTokenPath
            enable_tun = $false
            work_dir = (Join-Path $agentDir "work")
            allow_insecure_http = $true
        }
        $configPath = Join-Path $agentDir "agent.json"
        [System.IO.File]::WriteAllText($configPath, ($config | ConvertTo-Json -Depth 5))
        Start-TestProcess (Join-Path $binDir "nat-test-agent.exe") @("-config=$configPath") "agent-$agentID" | Out-Null
    }

    $deadline = [DateTime]::UtcNow.AddSeconds(85)
    while (-not $hub.HasExited -and [DateTime]::UtcNow -lt $deadline) {
        Start-Sleep -Milliseconds 250
        $hub.Refresh()
    }
    if (-not $hub.HasExited) { throw "NAT test hub did not finish before timeout" }
    $hub.WaitForExit()
    if (-not (Test-Path -LiteralPath $OutputPath)) { throw "NAT test report was not created" }
    # Go emits UTF-8 without a BOM. Windows PowerShell 5.1 otherwise decodes it
    # using the active ANSI code page, which corrupts Chinese profile metadata
    # and can turn valid JSON into an unparsable string.
    $report = Get-Content -LiteralPath $OutputPath -Raw -Encoding UTF8 | ConvertFrom-Json
    if (-not $report.done) { throw "NAT test report is incomplete" }
    if (@($report.results).Count -ne 2) { throw "Expected two NAT test scenarios" }
    if (@($report.results | Where-Object { -not $_.passed }).Count -ne 0) { throw "One or more NAT test scenarios failed; inspect $OutputPath" }
    Write-Host "Loopback NAT harness smoke passed: $OutputPath"
}
finally {
    foreach ($process in $processes) {
        try {
            $process.Refresh()
            if (-not $process.HasExited) { Stop-Process -Id $process.Id -Force }
        } catch { }
    }
    Start-Sleep -Milliseconds 200
    if (Test-Path -LiteralPath $tempRoot) {
        $resolved = [System.IO.Path]::GetFullPath($tempRoot)
        if (-not $resolved.StartsWith($expectedPrefix, [System.StringComparison]::OrdinalIgnoreCase)) {
            throw "Refusing to remove unsafe temporary directory: $resolved"
        }
        Remove-Item -LiteralPath $resolved -Recurse -Force
    }
}

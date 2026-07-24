# virtual-lan

Architecture, roadmap, stability criteria, and the required per-change progress
log are maintained in [`doc/DEVELOPMENT.md`](doc/DEVELOPMENT.md).

`virtual-lan` is a runnable room-based virtual LAN with a Windows desktop
client. A user can create an account, add friends, create or join a room, and
start the encrypted virtual network from one interface. Its data plane connects
Wintun to `wireguard-go` through a custom transport, so the same UDP socket,
NAT traversal, and relay fallback carry both WireGuard handshakes and encrypted
IP traffic.

## What works now

- A native Wails v2 Windows window with Vue 3 + TypeScript, first-run setup,
  Material-style navigation, dark/light themes, tray operation, and an optional
  auto-starting privileged network service.
- Persistent users, local device credentials, bearer sessions, friend requests,
  request cancellation/rejection, removable friendships, rooms, ownership,
  eight-character invite codes, room invites, member leave, and owner deletion.
- A room/friend UI that can create and join rooms, invite accepted friends, and
  remove friends or members, leave/delete rooms, and start or stop the network
  core without using a terminal.
- End-to-end encrypted room text chat with idempotent send confirmation,
  per-user unread cursors, bounded history, encrypted local history, and live
  WebSocket notifications through the local desktop service. The UI shows
  optimistic sending, failures, and safe idempotent retry with the same client ID.
- Consent-gated P2P file transfer over the virtual LAN with native Windows file
  dialogs, 1 MiB chunk hashes, whole-file SHA-256 verification, progress,
  pause/resume, cancellation, encrypted restart recovery, direct/relay path and
  ETA display, plus relay fallback.
- In-memory network-presence coordinator with peer expiry and token authentication.
- Persistent X25519 device identities; private keys never leave the client.
- A real WireGuard unicast data plane backed by `wireguard-go`.
- A custom WireGuard bind that dynamically selects a validated direct path or
  the UDP relay without opening a second socket.
- Room-bound, per-peer AES-256-GCM encryption with replay rejection for hole
  punching, diagnostics, and broadcast/multicast fanout.
- Coordinator-managed stable virtual IPv4 leases from a configurable pool.
- Virtual IPv4 routing with source-spoof rejection.
- Subnet broadcast and IPv4 multicast replication to room members.
- Optional Wintun creation plus IPv4, route, and conservative MTU configuration.
- Compact binary transport envelopes with legacy `VLAN1` JSON decode support.
- A shared UDP socket per client.
- Local-interface candidate collection.
- Minimal RFC 8489 STUN client and server for public endpoint discovery.
- Simultaneous UDP hole-punch probes between room peers.
- Direct-path validation and automatic expiry.
- Authenticated UDP relay registration and relay fallback.
- Renewable room tickets with membership-version revocation and relay
  introspection, plus account-bound device public-key pinning.
- Interactive or periodic diagnostic messages over direct or relayed paths.
- An in-memory two-node WireGuard handshake and encrypted IPv4 integration test.
- Unit and integration tests for the desktop API, social lifecycle, direct/relay
  WireGuard carriers, STUN, room membership, and path expiry.

With `-tun` enabled, ordinary unicast virtual IP packets use WireGuard.
Subnet-broadcast and IPv4-multicast packets are authenticated, encrypted, and
replicated through the AES-GCM fanout path. Diagnostic text messages also use
that path. Internet deployment still needs HTTPS, rate limiting, audit logs,
internal-service network isolation, and user-verifiable signed invitations.

## Windows desktop client

Build the Go-only compatibility release folders:

```powershell
.\scripts\build-windows.ps1
```

Build the Wails + Vue desktop release (this also builds the Go compatibility
components):

```powershell
.\scripts\build-wails-windows.ps1
```

The Wails client folder contains `virtual-lan.exe`, `desktop-service.exe`,
`client.exe`, and the official signed `wintun.dll`. Keep the four files together
and double-click `virtual-lan.exe`.
Without the optional background service, the compatibility launcher requires
administrator approval to create and configure the virtual adapter.

For the Tailscale-style background architecture, the release also includes
`virtual-lan-network-service.exe` and installation scripts. Run
`install-network-service.ps1` once as administrator: it installs the trusted
network runtime under Program Files and registers the auto-starting
`VirtualLANNetwork` service. Afterwards Wails runs as a normal user, closing
the window does not tear down a service-managed adapter, and reopening the UI
reattaches to the existing state. See
[`doc/WINDOWS_SERVICE.md`](doc/WINDOWS_SERVICE.md).

The UI calls typed Wails bindings (`RoomService`, `PeerService`,
`DiscoveryService`, `TunnelService`, `FileTransferService`, and
`SettingsService`). During the migration those bindings communicate with the
existing Go desktop service over a loopback-only HTTP/WebSocket gateway, so the
tested Go NAT traversal and security behaviour remains unchanged. The service
is started and stopped by the Wails process and is not exposed to the Vue layer.

On the first run, the distributed client is preconfigured for the
`shuan.space` deployment. Advanced settings accept a comma-separated STUN
fallback list; each hostname is tried over IPv6 and IPv4 before the next
server. Relay settings accept UDP and WSS endpoints in the same comma-separated
value; direct P2P remains preferred, and WSS over HTTPS 443 is used when the
UDP relay cannot be confirmed. A custom deployment can replace the coordinator, STUN, relay, and
deployment-token values. Known legacy localhost and single-node defaults are
automatically migrated on startup while explicit custom deployments are
preserved. Afterwards the normal flow is:

1. Create a room and share its eight-character invite code, or add a user as a
   friend and invite that friend directly.
2. Every member opens the room and clicks **连接房间**.
3. The UI shows the assigned virtual IP, connection state, direct-path count,
   online members, and diagnostic logs.
4. To send a file, select a room member and click **选择文件并发送**. The receiver
   must click **接受并选择位置** before any bytes are written. Paused downloads
   retain a verified partial file; cancelling deletes it. If the desktop process
   restarts, active jobs are restored in a paused state and the receiver must
   explicitly click continue before writing resumes.

The desktop executable is a local launcher; a shared internet deployment still
needs one coordinator, STUN service, and relay service. The server release
folder and `START-SERVER.txt` contain those programs and port requirements.

For a Linux server, the repository now includes a hardened Docker Compose stack
for the coordinator, STUN, relay, automatic HTTPS, Docker secrets, and
persistent state. See [`doc/DOCKER_DEPLOYMENT.md`](doc/DOCKER_DEPLOYMENT.md).

## Repository layout

```text
virtual-lan/
├─ cmd/
│  ├─ client/             diagnostic peer client
│  ├─ desktop/            Go local desktop service and compatibility web UI
│  ├─ wails-desktop/      Wails v2 + Vue 3 + TypeScript Windows application
│  ├─ coordinator/        room and endpoint coordinator
│  ├─ stun-server/        minimal STUN Binding server
│  └─ relay-server/       UDP + WebSocket fallback relay
├─ control/
│  ├─ protocol/           coordinator data model
│  ├─ server/             network-presence state and HTTP API
│  └─ social/             persistent users, friends, sessions, and rooms
├─ transport/
│  ├─ candidates/         local endpoint discovery
│  ├─ packet/             discovery/relay datagram envelope
│  ├─ pathmanager/        validated direct-path state
│  └─ stun/               STUN codec
├─ client/device/         persistent local X25519 identity
├─ client/filetransfer/   consent, chunk hashes, and resumable file I/O
├─ client/routing/        virtual IPv4 routes and anti-spoofing
├─ client/tun/            Windows Wintun adapter
└─ tunnel/
   ├─ wireguard/          wireguard-go engine, TUN adapter, and custom bind
   ├─ secure/             authenticated encrypted message transport
   ├─ memory/             deterministic test adapter
   └─ tunnel.go           packet-device boundary
```

## Run locally

Use three terminals for the shared services. Pick a non-empty registration
token and a separate server-only ticket secret of at least 32 characters. The
ticket secret must be identical on the coordinator and relay and must never be
entered into a client. The relay also checks live membership through the
coordinator; use the same internal token on both services:

The packaged desktop defaults to `https://shuan.space`; local development can
override it with `http://127.0.0.1:8080`, which only works after the coordinator
is running on the same computer. A refused connection on `/v1/social/login`
means that no coordinator is listening there. Two computers must not both use
their own `127.0.0.1`.

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
$env:VIRTUAL_LAN_TICKET_SECRET = 'replace-with-a-server-only-32-character-secret'
$env:VIRTUAL_LAN_INTERNAL_TOKEN = 'replace-with-another-server-only-secret'
$env:VIRTUAL_LAN_ADMIN_TOKEN = 'replace-with-a-third-server-only-secret'
go run ./cmd/coordinator
```

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
go run ./cmd/stun-server
```

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
$env:VIRTUAL_LAN_TICKET_SECRET = 'replace-with-a-server-only-32-character-secret'
$env:VIRTUAL_LAN_INTERNAL_TOKEN = 'replace-with-another-server-only-secret'
go run ./cmd/relay-server -http-listen :8081
```

For the normal UI flow, build and run the desktop app:

```powershell
go build -o .\bin\client.exe .\cmd\client
go build -o .\bin\desktop-console.exe .\cmd\desktop
.\bin\desktop-console.exe -no-elevate
```

Open two desktop clients on different computers, create or join the same room,
then click **连接房间**. `-no-elevate` is only for UI development; omit it when
using the Wintun adapter.

For protocol diagnostics without the UI, leave
`VIRTUAL_LAN_TICKET_SECRET` unset on the coordinator and relay to enable legacy
development mode, then start two peers:

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
go run ./cmd/client -name alice -state .\bin\alice-identity.json -room game-1 -stun 127.0.0.1:3478 -relay 127.0.0.1:3479 -message 'hello from alice'
```

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
go run ./cmd/client -name bob -state .\bin\bob-identity.json -room game-1 -stun 127.0.0.1:3478 -relay 127.0.0.1:3479 -message 'hello from bob'
```

Each client should log `direct path established`, followed by messages marked
`encrypted message via direct`. Text entered on standard input is encrypted and
broadcast to all current peers.

To verify relay fallback, add `-disable-direct` to both clients. Messages should
then be logged as `encrypted message via relay`. To force the WebSocket path in
local development, use `-relay ws://127.0.0.1:8081/v1/relay`; production uses
`wss://your-domain/v1/relay` behind Caddy or OpenResty on TCP 443.

## Current security boundary

- Unicast IP packets are encrypted and authenticated by WireGuard end to end.
- Hole-punch probes, diagnostics, and broadcast/multicast fanout use the
  separate room-bound AES-256-GCM channel.
- A relay can see room, source, target, packet size, and timing, but not IP or
  diagnostic-message content.
- A copied encrypted packet is rejected as a replay, and modified ciphertext is rejected.
- Registration pins the device X25519 public key to the account. Existing
  accounts migrate after the device credential is checked; every heartbeat is
  then matched against the pinned key. A malicious coordinator can still alter
  its own database until user-verifiable fingerprints or signed invitations are
  implemented. TLS protects normal deployments from network tampering.
- When `VIRTUAL_LAN_TICKET_SECRET` is configured, the social service issues
  short-lived HMAC tickets scoped to a room, registered device, and user. The
  desktop renews them before expiry without restarting the tunnel.
- Each ticket has a unique ID and a persisted membership-grant version. The
  coordinator verifies the live membership and pinned public key on every
  heartbeat. The relay rechecks live membership through the coordinator on each
  five-second endpoint registration and removes an endpoint when authorization
  fails; UDP data is only forwarded from the registered source address, while
  WSS data is bound to the authenticated connection, room, and device identity.
- The deployment-wide token remains only for account registration/login and
  legacy development mode. The ticket signing secret is server-only.
- Removing a room member invalidates that membership version immediately in the
  control plane. Coordinator heartbeats are rejected on the next two-second
  cycle and relay access is removed on the next five-second registration.
- Room chat uses a fresh content key and ephemeral X25519 key per message. The
  content key is wrapped separately for every current room member with
  HKDF-SHA256 and AES-256-GCM; the coordinator persists only ciphertext and
  routing metadata. Membership changes advance the room key epoch so removed
  members cannot decrypt later messages. Decrypted history is cached locally in
  an AES-GCM file keyed from the device identity. HTTPS is still required to
  protect metadata and APIs, and peer-key verification remains a future hardening
  step because a malicious coordinator could substitute advertised device keys.
- File bytes travel only through the WireGuard virtual network. The coordinator
  stores routing metadata and an active-transfer access token, but never file
  contents or local paths. The local web UI receives neither paths nor tokens;
  terminal transfers clear the stored token. Public coordinator deployments
  must use HTTPS because file names, sizes, hashes, participants, and active
  tokens are sensitive metadata. Active local job paths and tokens are stored in
  a device-bound AES-256-GCM file so another device identity cannot recover them.
- The relay limits relayed payload per registered node to 32 MiB/s with a 4 MiB
  burst by default. Server operators can change `-bandwidth-rate` and
  `-bandwidth-burst`; a zero rate disables the limit. Direct P2P traffic does not
  pass through this limiter.

When the relay runs on another host, set
`VIRTUAL_LAN_TICKET_INTROSPECTION_URL` to the coordinator's HTTPS URL ending in
`/v1/tickets/introspect`. Its default is the colocated
`http://127.0.0.1:8080/v1/tickets/introspect`.

The optional account-administration API is enabled only when
`VIRTUAL_LAN_ADMIN_TOKEN` contains at least 32 characters. It can disable an
account, enable it, or revoke all sessions and outstanding room tickets:

```powershell
$headers = @{ 'X-Virtual-LAN-Admin-Token' = $env:VIRTUAL_LAN_ADMIN_TOKEN }
Invoke-RestMethod -Method Post -Headers $headers http://127.0.0.1:8080/v1/admin/users/alice/disable
Invoke-RestMethod -Method Post -Headers $headers http://127.0.0.1:8080/v1/admin/users/alice/enable
Invoke-RestMethod -Method Post -Headers $headers http://127.0.0.1:8080/v1/admin/users/alice/revoke-sessions
```

Administrative endpoints must be restricted to a trusted management network
and served over HTTPS. Security events are appended as credential-free JSONL to
`bin/coordinator-audit.jsonl` by default; override it with
`VIRTUAL_LAN_AUDIT_LOG` or `-audit-log`. Ticket introspection defaults to 200
requests/second with a burst of 400 per source and can be tuned with
`-introspection-rate` and `-introspection-burst`.

For an internet test, bind the services to public interfaces, allow UDP ports
3478 and 3479 plus TCP 8080, and give clients the public service addresses.
Production deployments must put the coordinator behind HTTPS.

## Enable the virtual adapter on Windows

The repository currently includes the official signed Wintun DLL described in
[`third_party/wintun/README.md`](third_party/wintun/README.md). Run the client
from an elevated terminal because creating and configuring a network adapter
normally requires administrator privileges:

```powershell
go run ./cmd/client `
  -name alice `
  -room game-1 `
  -state .\bin\alice-identity.json `
  -stun stun.example.com:3478 `
  -relay relay.example.com:3479 `
  -tun `
  -tun-name VirtualLAN `
  -wintun-dll .\third_party\wintun\wintun.dll
```

The coordinator assigns an address from `10.231.0.0/16` by default. Override
the pool with `coordinator -ip-pool 10.90.0.0/16`. The client installs only the
virtual subnet route and never changes the default gateway. It also calculates
an MTU that keeps direct and double-wrapped relay datagrams within a
conservative 1200-byte UDP payload budget.

## Verification

```powershell
go test ./...
go vet ./...
go build ./cmd/...
node --check .\cmd\desktop\web\app.js
Push-Location .\cmd\wails-desktop
go test ./...
go vet ./...
Push-Location .\frontend
npm run build
Pop-Location
Pop-Location
```

## Next milestone

1. Pin peer identities through signed invitations or verified fingerprints.
2. Validate encrypted restart recovery and large-file direct/relay switching
   across two real Windows networks, including sleep and network changes.
3. Add server-wide/room-level relay quotas and multi-instance shared accounting
   if deployment measurements show the per-node limiter is insufficient.
4. Complete the Wails migration of encrypted voice controls and all secondary
   member-management actions, then remove the compatibility web UI only after
   equivalent end-to-end tests pass.
5. Install the Go network core as a Windows service so routine UI launches do not
   require UAC, and add signed installers plus automatic updates.
6. Add native Linux TUN support and cross-platform route configuration.
7. Add broadcast rate limits, path-MTU discovery, and packet-flow metrics.

# Virtual LAN Wails desktop

This directory contains the native Windows UI:

- Wails v2.13.0 hosts the WebView2 window and typed Go bindings.
- Vue 3 + TypeScript renders the player lobby.
- The existing Go desktop service remains a sidecar during migration so the
  tested P2P, Wintun, chat, file, and voice backend behaviour is preserved.

Build from the repository root with:

```powershell
.\scripts\build-wails-windows.ps1
```

The resulting folder is `bin/release/virtual-lan-wails-windows-amd64`.
Keep `virtual-lan.exe`, `desktop-service.exe`, `client.exe`, and `wintun.dll`
together.

For isolated checks in this directory:

```powershell
go test ./...
go vet ./...
Push-Location frontend
npm ci
npm run build
Pop-Location
wails build -platform windows/amd64
```

The Wails executable is not yet code-signed. The bundled Wintun DLL retains its
official valid signature.

# Virtual LAN Wails 桌面端

此目录包含 Virtual LAN 的原生 Windows 桌面界面：

- Wails v2.13.0 承载 WebView2 窗口和强类型 Go Binding。
- Vue 3 + TypeScript 实现玩家大厅、房间、好友、聊天、文件和设置页面。
- 迁移期间继续使用现有 Go 桌面服务作为 Sidecar，保留已经验证过的 P2P、Wintun、聊天、文件和语音后端行为。
- Windows 后台网络服务独立持有虚拟网卡权限，关闭 Wails 窗口不会停止服务托管的网络。

在仓库根目录构建：

```powershell
.\scripts\build-wails-windows.ps1
```

默认输出目录：

```text
bin/release/virtual-lan-wails-windows-amd64
```

请保持以下文件位于同一目录：

```text
virtual-lan.exe
desktop-service.exe
client.exe
virtual-lan-network-service.exe
wintun.dll
install-network-service.ps1
uninstall-network-service.ps1
```

首次使用时以管理员身份运行 `install-network-service.ps1`，以后可以用普通权限启动 `virtual-lan.exe`。

在此目录执行独立检查：

```powershell
go test ./...
go vet ./...
Push-Location frontend
npm ci
npm run build
Pop-Location
..\..\bin\tools\wails.exe build -platform windows/amd64
```

Wails 可执行文件目前尚未进行代码签名。随包分发的 Wintun DLL 保留官方有效数字签名。

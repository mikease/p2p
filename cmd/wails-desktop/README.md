# Virtual LAN Wails 桌面端

此目录包含 Virtual LAN 的原生 Windows 桌面界面：

- Wails v2.13.0 承载 WebView2 窗口和强类型 Go Binding。
- Vue 3 + TypeScript 实现玩家大厅、房间、好友、聊天、文件和设置页面。
- 迁移期间继续使用现有 Go 桌面服务作为 Sidecar，保留已经验证过的 P2P、Wintun、聊天、文件和语音后端行为。
- 桌面应用以管理员权限直接管理 Wintun；登录后自动加入唯一的全局设备网络，聊天房间切换不重启网卡，也不安装后台网络服务。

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
wintun.dll
START-HERE.txt
```

双击 `virtual-lan.exe` 并同意管理员权限确认即可。登录后会自动建立全局虚拟网络，不需要先进入房间。右上角关闭按钮默认隐藏到托盘；设置为直接关闭或使用托盘退出时会同步断开网络。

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

# Virtual LAN Windows 后台网络服务

`VirtualLANNetwork` 是只负责虚拟网卡、P2P/Relay 和 `client.exe` 生命周期的 Windows 服务。Wails 界面、托盘、文件选择和聊天加密仍运行在当前用户会话，避免把交互界面放进 Windows Session 0。

## 安装

完整 Wails 发布目录包含：

- `virtual-lan-network-service.exe`
- `client.exe`
- `wintun.dll`
- `install-network-service.ps1`
- `uninstall-network-service.ps1`

首次使用时退出旧版 Virtual LAN，右键用 PowerShell 运行 `install-network-service.ps1` 并同意管理员授权。脚本会：

1. 将三个网络运行文件复制到受普通用户保护的 `%ProgramFiles%\Virtual LAN`，避免 LocalSystem 从可写下载目录运行程序。
2. 在当前用户 `%AppData%\virtual-lan` 创建 256 位本机 IPC 令牌，并只允许当前用户、SYSTEM 和管理员读取。
3. 注册自动启动、失败自动重启的 `VirtualLANNetwork` 服务。
4. 立即启动服务；控制端仅监听 `127.0.0.1:47821`。

验证：

```powershell
Get-Service VirtualLANNetwork
Get-Content "$env:APPDATA\virtual-lan\network-service.log" -Tail 50
```

应用“设置与诊断”应显示“Windows 后台网络服务已运行”。安装后 Wails 不需要以管理员身份启动；关闭 Wails 窗口不会停止服务托管的虚拟网卡。重新打开界面会重新读取服务状态。

## 更新

新版本发布后，在新发布目录再次以管理员身份运行 `install-network-service.ps1`。脚本会停止旧服务、覆盖 Program Files 中的受保护运行文件、更新服务命令行并重新启动，不会删除账号、设备身份、聊天记录或文件任务。

## 卸载

以管理员身份运行：

```powershell
.\uninstall-network-service.ps1
```

默认删除 Windows 服务及 Program Files 中的网络运行文件，保留用户数据和 IPC 令牌。确实需要删除本机服务令牌时使用：

```powershell
.\uninstall-network-service.ps1 -RemoveLocalToken
```

该参数不会删除 `identity.json`、`desktop.json`、聊天记录或已接收文件。

## 安全边界

- 服务端 API 只接受回环地址请求，并要求至少 256 位随机 Bearer Token。
- 服务只从管理员保护的 Program Files 目录运行 `client.exe` 和加载 `wintun.dll`，控制请求不能指定其他可执行文件或 DLL。
- 服务的状态目录在安装时固定到当前用户 Virtual LAN 目录，普通 IPC 请求不能切换身份文件或任意写入路径。
- 房间票据仍由桌面端向 Coordinator 申请并自动续期；Windows 服务只持有当前网络会话所需的短期票据。
- 当前阶段仍以单个活动房间作为网络授权范围。登录即加入全局授权网络需要下一阶段把房间 ACL、稳定虚拟 IP 和多房间节点集合下沉到网络核心，不能用“自动点击所有房间”代替。

# Virtual LAN

Virtual LAN 是一个面向 Windows 玩家的虚拟局域网联机工具。用户可以注册账号、添加好友、创建或加入房间，并通过同一个桌面客户端完成 NAT 穿透、P2P 联机、加密聊天、文件传输和语音通话。

项目架构、开发路线、稳定性标准和每次开发进度统一记录在[开发文档](doc/DEVELOPMENT.md)中。

> 从 1.1.0 开始采用“应用生命周期内的全局设备网络”：登录后自动加入唯一的虚拟局域网，聊天房间只负责群聊、文件和语音权限，切换房间不会重启 Wintun。项目不安装 Windows 后台网络服务；真正退出应用时同步断开网络。

## 下载

Windows 内测版可直接从 GitHub Releases 下载：

- [Virtual LAN v1.1.2](https://github.com/mikease/p2p/releases/tag/v1.1.2)
- Release 同时提供 Windows amd64 安装包和免安装 ZIP。

仓库当前源码为 1.2.0 开发线；在正式 Authenticode 签名和跨公网真机验收完成前，不会把本地生成的未签名测试包冒充新的 Release。

首次使用时解压全部文件，双击 `virtual-lan.exe` 并同意管理员权限确认。安装版和免安装版都不需要单独配置网络服务。

## 已实现功能

### 桌面客户端

- Wails v2 + Vue 3 + TypeScript 原生 Windows 桌面界面。
- Material 风格导航、深色/浅色主题、系统托盘和首次运行引导。
- 桌面应用直接持有虚拟网卡权限，登录后自动加入全局设备网络；切换聊天房间不重启网络。
- 自动配置 `shuan.space` 协调服务、多 STUN 回退，以及可扩展的多地区 UDP/QUIC/WSS 中继地址。
- 设置页显示实时中继评分、ICE、路由器端口映射、游戏网络配置、防火墙修复和双重签名更新状态。

### 好友、房间与聊天

- 用户名和密码注册、登录，本机设备身份和会话持久化。
- 添加或删除好友，接受、拒绝或取消好友申请，显示在线状态。
- 创建、加入、退出和删除房间，使用 8 位邀请码或直接邀请好友。
- 房主可以移除成员；成员权限被撤销后立即失去对应聊天、文件和语音权限。如果双方既不是好友、也不再共享任何房间，默认策略还会撤销双方的全局虚拟网络访问。
- 房间文字消息端到端加密，支持未读计数、本地加密历史、实时通知、发送失败和幂等重试。
- 需接收方明确同意的 P2P 文件传输，支持分块校验、暂停、继续、取消和断点恢复。
- 一对一 WebRTC/Opus 语音基础能力，麦克风权限只在用户主动呼叫或接听后申请。

### 网络核心

- Wintun 虚拟网卡与 `wireguard-go` 单播数据面。
- 客户端共享一个 UDP Socket，完成 STUN、标准 ICE、IPv4/IPv6 候选检查和同时 UDP 打洞，并可选申请 UPnP、NAT-PMP 或 PCP 映射。
- 优先选择经过验证的 P2P 直连路径，失败后按 RTT、抖动、丢包和优先级评分自动选择 UDP、QUIC DATAGRAM 或 WSS Relay。
- “链接”页按设备准确显示 `P2P 直连`、`UDP 中继`、`WSS 中继` 或 `离线`，不再把两种中继合并成模糊状态。
- 本机网卡、地址或 NAT 映射变化后会自动刷新候选地址、清除旧路径并重新打洞，不需要重启 Wintun 或切换聊天房间。
- 协调服务器按设备分配并持久化稳定的虚拟 IPv4 地址，默认地址池为 `10.231.0.0/16`；重启服务器后地址保持不变。
- 按游戏白名单复制发现流量，覆盖 Minecraft Java/Bedrock、Factorio、Source 与 Terraria 端口说明；未知广播、错误端口和畸形包不会扩散到远端。详细规则见[游戏网络配置](doc/GAME_PROFILES.md)。
- 普通单播流量由 WireGuard 端到端保护；打洞、诊断和广播/组播使用全局网络绑定的 AES-256-GCM 通道。
- 支持短期全局网络票据、账号版本撤销、设备公钥固定和 Relay 实时权限内省；房间票据仅保留给旧客户端兼容。
- 全局网络默认采用 `social` 授权策略：同账号设备、好友设备和共同房间成员设备可互访；移除最后一条社交关系后，相关设备会在下一次心跳从彼此路由表中移除。

## 总体架构

```text
┌──────────────────────────────────────┐
│ Wails + Vue 桌面客户端               │
│ 首页、房间、好友、聊天、文件、设置     │
└──────────────────┬───────────────────┘
                   │ 本机受限 IPC
┌──────────────────▼───────────────────┐
│ Go 桌面服务                          │
│ 账号、全局网络、消息加密、文件与语音    │
└──────────────────┬───────────────────┘
                   │ Token 保护的回环接口
┌──────────────────▼───────────────────┐
│ Go 联机核心（随应用启动与关闭）        │
│ Wintun、WireGuard、打洞、路径与中继    │
└──────────────────┬───────────────────┘
                   │
        ┌──────────┴──────────┐
        │                     │
┌───────▼────────┐   ┌────────▼────────┐
│ Coordinator    │   │ STUN / Relay    │
│ 账号与控制面    │   │ 公网映射与兜底   │
└────────────────┘   └─────────────────┘
```

网络数据面把 Wintun 连接到 `wireguard-go` 的自定义 Bind。WireGuard 握手和加密 IP 包复用同一个 UDP Socket、NAT 穿透状态和中继回退，不额外打开第二套传输通道。

## Windows 客户端

### 使用发布包

完整目录应包含：

```text
virtual-lan.exe
desktop-service.exe
client.exe
wintun.dll
START-HERE.txt
```

启动客户端：

1. 保持上述文件位于同一目录。
2. 运行 `virtual-lan.exe` 并同意管理员权限确认。
3. 登录后会自动加入全局虚拟局域网，不需要先创建房间。
4. 右上角关闭按钮默认隐藏到托盘并保持网络；设置为“直接关闭”或从托盘退出时，应用会同步断开网络。

安装包升级时会自动清理旧版本遗留的 `VirtualLANNetwork` 服务。详细说明见 [Windows 网络生命周期文档](doc/WINDOWS_SERVICE.md)。

正式签名与更新清单发布流程见 [Windows 签名与自动更新](doc/RELEASE_SIGNING.md)；两台至多台真机测试见 [跨 NAT 自动化测试](doc/NAT_TESTING.md)。

### 从源码构建

构建 Go 兼容客户端和 Windows 服务端：

```powershell
.\scripts\build-windows.ps1
```

构建完整 Wails + Vue 桌面发布包：

```powershell
.\scripts\build-wails-windows.ps1
```

默认输出目录为：

```text
bin/release/virtual-lan-wails-windows-amd64
```

## 公网服务器部署

公网使用至少需要：

| 服务 | 默认端口 | 用途 |
|---|---:|---|
| Coordinator | TCP 8080，生产环境经 HTTPS 443 反代 | 账号、好友、房间、候选交换、票据和聊天密文 |
| STUN | UDP 3478 | 获取公网 UDP 映射 |
| Relay | UDP 3479 | P2P 失败后的 UDP 中继 |
| WSS Relay | TCP 8081，生产环境经 HTTPS 443 反代 | UDP 被阻断时的 WSS 中继 |

Linux 服务器推荐使用仓库内的 Docker Compose 部署，详细步骤见 [Docker 公网服务器部署](doc/DOCKER_DEPLOYMENT.md)。

已部署服务器更新 Coordinator：

```bash
cd /home/p2p
git pull
cd deploy/docker
docker compose -f compose.yml -f compose.openresty.yml up -d --build coordinator
```

## 本地开发

### 启动 Coordinator

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
$env:VIRTUAL_LAN_TICKET_SECRET = 'replace-with-a-server-only-32-character-secret'
$env:VIRTUAL_LAN_INTERNAL_TOKEN = 'replace-with-another-server-only-secret'
$env:VIRTUAL_LAN_ADMIN_TOKEN = 'replace-with-a-third-server-only-secret'
go run ./cmd/coordinator
```

### 启动 STUN

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
go run ./cmd/stun-server
```

### 启动 Relay

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
$env:VIRTUAL_LAN_TICKET_SECRET = 'replace-with-a-server-only-32-character-secret'
$env:VIRTUAL_LAN_INTERNAL_TOKEN = 'replace-with-another-server-only-secret'
go run ./cmd/relay-server -http-listen :8081
```

票据密钥必须在 Coordinator 和 Relay 之间保持一致，不能写入客户端。Relay 的内部成员权限检查使用独立的 `VIRTUAL_LAN_INTERNAL_TOKEN`。

### 启动开发桌面端

```powershell
go build -o .\bin\client.exe .\cmd\client
go build -o .\bin\desktop-console.exe .\cmd\desktop
.\bin\desktop-console.exe -no-elevate
```

`-no-elevate` 只适合不创建 Wintun 的 UI 开发。真正使用虚拟网卡时，应直接以管理员权限运行桌面应用。

### 无 UI 协议诊断

Alice：

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
go run ./cmd/client -name alice -state .\bin\alice-identity.json -room game-1 -stun 127.0.0.1:3478 -relay 127.0.0.1:3479 -message 'hello from alice'
```

Bob：

```powershell
$env:VIRTUAL_LAN_TOKEN = 'local-development-only'
go run ./cmd/client -name bob -state .\bin\bob-identity.json -room game-1 -stun 127.0.0.1:3478 -relay 127.0.0.1:3479 -message 'hello from bob'
```

直连建立后应看到 `direct path established` 和 `encrypted message via direct`。为两端增加 `-disable-direct` 可验证 UDP Relay；使用 `-relay ws://127.0.0.1:8081/v1/relay` 可强制验证本地 WebSocket Relay。

## Windows 虚拟网卡

仓库包含官方签名的 Wintun DLL，来源和校验信息见 [Wintun 运行库说明](third_party/wintun/README.md)。手工启动客户端示例：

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

客户端只安装虚拟子网路由，不修改系统默认网关。MTU 会按直连和双层中继的开销自动设置，确保数据包适合保守的 1200 字节 UDP 载荷预算。

## 安全边界

- Wintun 普通单播 IP 包由 WireGuard 端到端加密和认证。
- 打洞、诊断、广播和组播使用全局网络绑定的 AES-256-GCM 通道，并拒绝重放包和被修改的密文。
- Relay 可以看到全局网络作用域、源节点、目标节点、包大小和时间，但不能读取 IP 包或诊断消息正文。
- 注册时会把 X25519 设备公钥固定到账户；客户端私钥不会离开本机。
- 全局网络票据绑定用户、设备和账号安全版本，并由 Coordinator 与 Relay 持续复查；删除设备、重置密码、撤销会话或禁用账号会让旧票据失效。
- 房间只授权聊天、文件与语音；成员被移除或主动退出后，聊天密钥周期同步轮换。
- 聊天正文使用每条消息独立的内容密钥，分别为当前成员封装；Coordinator 只保存密文和路由元数据。
- 文件字节只通过虚拟局域网传输；Coordinator 不保存文件内容和本机路径。
- 公开部署必须使用 HTTPS，并保护管理令牌、票据签名密钥和内部服务令牌。

目前尚未实现用户可验证的好友密钥指纹或签名邀请，因此恶意 Coordinator 仍可能替换对端公布的设备公钥。这是正式公开运营前必须继续加固的边界。

## 测试与验证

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

## 仓库结构

```text
virtual-lan/
├─ cmd/
│  ├─ client/             网络核心客户端
│  ├─ desktop/            Go 本地桌面服务与兼容 Web UI
│  ├─ wails-desktop/      Wails + Vue Windows 桌面应用
│  ├─ coordinator/        账号、房间和网络协调服务
│  ├─ stun-server/        STUN Binding 服务
│  └─ relay-server/       UDP/WSS 中继服务
├─ control/
│  ├─ protocol/           协调协议数据模型
│  ├─ server/             网络在线状态与 HTTP API
│  └─ social/             用户、好友、房间和聊天持久化
├─ transport/
│  ├─ candidates/         本机和公网候选收集
│  ├─ packet/             发现与中继数据包封装
│  ├─ pathmanager/        直连路径验证和过期管理
│  └─ stun/               STUN 编解码
├─ client/
│  ├─ device/             X25519 设备身份
│  ├─ filetransfer/       文件传输与断点恢复
│  ├─ routing/            虚拟 IPv4 路由和反欺骗
│  └─ tun/                Windows Wintun
└─ tunnel/
   ├─ wireguard/          wireguard-go、TUN 和自定义 Bind
   ├─ secure/             加密功能消息通道
   └─ memory/             确定性测试适配器
```

## 后续计划

1. 增加 P2P 优先聊天数据面，同时保留加密存储转发作为离线兜底。
2. 增加网络 ACL，让用户可选择“所有账号可互访”或“仅好友/授权组可互访”。
3. 完成 MSI 安装器、代码签名和自动更新。
4. 在两台不同 NAT 的真实 Windows 设备上持续验证游戏、文件和语音长时间运行。
5. 增加用户可验证的设备指纹或签名邀请。
6. 支持 Linux TUN 和跨平台路由配置。

# 跨 NAT 真机自动化测试

这套工具用于两台到多台真实 Windows 电脑，不用单机网络命名空间冒充不同 NAT。每台电脑运行一个 `nat-test-agent.exe`，Agent 只主动访问公网 Hub 和既有 Virtual LAN 服务，因此路由器不需要给 Agent 开放入站端口。Hub 只下发两个固定能力：正常直连探测、禁用直连验证中继；它不能执行任意命令、读文件、控制桌面或访问剪贴板。

## 测试内容

一次运行会自动完成并继续下一项，即使前一项失败也会把结果写入报告：

1. `direct-preferred`：启用正常打洞，要求每一对真机均显示 `p2p`，并验证候选、状态新鲜度和双向端到端加密测试消息。
2. `relay-only`：重启本机测试客户端并禁用直连，要求每一对真机均使用 `udp_relay`、`quic_relay` 或 `wss_relay`，同时继续收到加密测试消息。
3. 使用 `-require-tun` 时，两阶段还要求 Wintun 就绪，并从每台机器 Ping 每个远端稳定虚拟 IP。

最终 JSON 包含各节点候选、实际 P2P 端点、中继评分、发送/接收计数、虚拟网卡错误和逐对检查。报告可能包含公网/局域网 IP、设备公钥和主机名，应按诊断资料保护，不要公开上传。

## 1. 准备 Hub

生成至少 32 字符的随机 Hub 令牌，保存到只有测试管理员可读的文件。在一台所有真机都能通过 HTTPS 访问的服务器运行：

```powershell
nat-test-hub.exe `
  -listen=127.0.0.1:8091 `
  -agents=home-pc,office-pc,mobile-laptop `
  -token-file=D:\VirtualLAN-Test\hub-token.txt `
  -scenario-duration=45s `
  -require-tun `
  -run-timeout=20m `
  -report=D:\VirtualLAN-Test\cross-nat-report.json
```

用 Caddy、Nginx 或现有 HTTPS 网关把专用测试域名反向代理到 `127.0.0.1:8091`。不要把 HTTP 明文 Hub 暴露到互联网；Agent 对非回环地址会拒绝 HTTP。Hub 令牌只用于本次测试，不应与协调器、Relay、管理员或账号密钥复用。

## 2. 准备每台真机

每台机器使用不同的 `agent_id`、测试账号和持久身份文件。测试账号应提前创建，并按照服务器的 `social` 策略互加好友或加入共同房间；`all` 策略无需额外关系。密码只保存在该机器的本地密码文件，Agent 不会上传密码、会话、设备凭据、房间票据或私钥。

示例 `nat-test-agent.json`：

```json
{
  "hub_url": "https://nat-test.example.com",
  "agent_id": "home-pc",
  "hub_token_file": "D:\\VirtualLAN-Test\\hub-token.txt",
  "client_path": "D:\\VirtualLAN\\client.exe",
  "coordinator": "https://shuan.space",
  "room": "mesh-global",
  "name": "home-pc",
  "state_file": "D:\\VirtualLAN-Test\\identity.json",
  "stun": "38.76.183.75:3478,stun.l.google.com:19302,global.stun.twilio.com:3478",
  "relay": "udp://relay.example.com:3479?id=east-udp&region=cn-east,quic://relay.example.com:3480?id=east-quic&region=cn-east,wss://relay.example.com/v1/relay?id=east-wss&region=cn-east",
  "username": "nat_home_pc",
  "password_file": "D:\\VirtualLAN-Test\\account-password.txt",
  "device_credential_file": "D:\\VirtualLAN-Test\\device-credential.txt",
  "enable_tun": true,
  "tun_name": "VirtualLAN",
  "wintun_dll": "D:\\VirtualLAN\\wintun.dll",
  "work_dir": "D:\\VirtualLAN-Test\\work"
}
```

Agent 用密码登录测试账号、绑定本机固定公钥并为每个阶段申请短期 `mesh-global` 票据。`device_credential_file` 第一次运行时自动生成，之后必须与 `identity.json` 一起保留。自建的旧兼容服务器也可以不填写账号字段，改用 `deployment_token_file`；正式公网不应向测试机器分发部署口令。

需要虚拟网卡检查时，以管理员身份启动 Agent，并先退出同一机器正在运行的 Virtual LAN 桌面网络，避免两个进程争用固定 Wintun。仅测试传输层时去掉 Hub 的 `-require-tun`，并把 `enable_tun` 设为 `false`。

```powershell
nat-test-agent.exe -config=D:\VirtualLAN-Test\nat-test-agent.json
```

所有预期 Agent 上线后，Hub 自动计时、切换阶段、生成报告并退出；Agent 收到完成状态后也会停止其子客户端并退出。某台机器掉线会暂停当前阶段而不是用剩余节点伪造通过，直到 `run-timeout` 输出部分报告并失败退出。

## 3. 本机框架冒烟

仓库提供回环冒烟脚本。它在系统临时目录构建并启动一个 Coordinator、一个 UDP Relay、一个 Hub 和两个 Agent，先验证 P2P，再强制 UDP Relay，最后清理限定前缀的临时目录：

```powershell
.\scripts\run-nat-test-smoke.ps1
```

结果写入 `bin\test-results\nat-test-loopback.json`。这只能证明编排、场景切换、状态采集和加密数据链路工作，不能替代不同运营商、不同路由器、IPv4 CGNAT、原生 IPv6和手机热点的真实测试。

## 推荐真机矩阵

- 家庭宽带 ↔ 手机热点：普通打洞、强制中继、Wintun Ping。
- 两个不同运营商家庭宽带：锥形 NAT 与对称 NAT 回退。
- IPv6 双栈 ↔ IPv6 双栈：确认选中全局 IPv6候选而不是 IPv4 Relay。
- 2、3、5 台同时在线：确认每一对路径、消息计数和 Hub 报告规模。
- 每阶段至少 30 分钟稳定性运行；切换 Wi-Fi/有线/热点后另开专门漫游测试报告。

自动报告只能描述观察到的事实。云安全组、运营商 UDP 限制、真实证书、多地区服务器和多台物理设备不可用时，测试应明确失败或未执行，不能把回环结果标成公网通过。

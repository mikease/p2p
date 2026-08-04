# 游戏网络配置

Virtual LAN 只把已启用游戏配置声明的 IPv4/UDP 广播或组播发现包复制给授权设备。未知端口、非 UDP、IPv4 分片、错误组播地址和畸形包会在发送端及接收端被丢弃；普通单播游戏流量仍按对方虚拟 IP 通过 WireGuard 传输。

默认启用以下内置配置：

| 配置 | 发现方式 | 已知端口 | 使用方式 |
| --- | --- | --- | --- |
| Minecraft Java | `224.0.2.60:4445/UDP` 组播 | `4445/UDP` 用于发现；开放到 LAN 的 TCP 端口由游戏动态选择 | 游戏内“对局域网开放”，好友从多人游戏列表加入，或使用虚拟 IP 与公告端口直连 |
| Minecraft Bedrock | 有限/子网广播 | `19132/UDP` IPv4、`19133/UDP` IPv6 | 使用 LAN 可见性或在服务器列表中填写主机虚拟 IP |
| Factorio | 有限/子网广播 | `34197/UDP` | 主机启用 LAN 可见性；也可通过虚拟 IP 直连 |
| Source 引擎 | 有限/子网广播 | `27015/UDP` | LAN 查询使用默认端口；自定义服务器端口时使用虚拟 IP 手工连接 |
| Terraria | 无需广播 | `7777/TCP` | 使用主机虚拟 IP 直接连接 |

Bedrock 默认端口以 [Microsoft Bedrock Dedicated Server properties](https://learn.microsoft.com/minecraft/creator/documents/bedrockserver/server-properties) 为准；Factorio 的 UDP 端口以 [Factorio Multiplayer 文档](https://wiki.factorio.com/Multiplayer) 为准；Source 默认服务器端口以 [Valve Developer Community](https://developer.valvesoftware.com/wiki/Source_Dedicated_Server) 为准。

## 启动参数

命令行客户端可显式选择内置配置：

```text
client.exe -game-profiles minecraft-java,minecraft-bedrock,factorio,source,terraria ...
```

未知配置会让客户端在创建网卡前失败关闭。路由只在当前 Wintun 会话存在，断开网络时显式删除；修复功能也会清理这两个程序自有发现路由。配置不会执行外部脚本、不会修改游戏文件，也不会为游戏进程开放公网防火墙端口。

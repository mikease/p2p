# Virtual LAN Docker 公网服务器部署

这套 Compose 同时运行 Virtual LAN 公网侧必需的三个服务：

| 服务 | 公网端口 | 用途 |
|---|---:|---|
| Caddy + Coordinator | TCP 80、TCP/UDP 443 | HTTPS、账号、好友、房间、候选交换与票据签发 |
| STUN | UDP 3478 | 获取客户端公网 UDP 映射 |
| Relay | UDP 3479、可选 QUIC UDP 3480、经反代的 WSS 443 | P2P 无法建立时转发端到端加密数据包，并按实时质量自动选择回退线路 |

Relay 与 Coordinator 的票据内省只通过 Docker 内部网络通信。公网 Caddy 会拒绝 `/v1/tickets/introspect` 和 `/v1/admin/*`，不会把内部令牌或管理入口暴露给客户端。

## 1. 服务器准备

服务器需要：

- 一个具有公网 IPv4 的 Linux 服务器；建议至少 1 核 CPU、1 GiB 内存。
- 已安装 Docker Engine 与 Docker Compose v2 插件。
- 一个域名，例如 `lan.example.com`，其 A 记录指向服务器公网 IPv4；使用 IPv6 时再配置 AAAA。
- 云厂商安全组和系统防火墙允许 TCP 80、TCP 443、UDP 3478、UDP 3479。启用 QUIC Relay 时还要允许 UDP 3480。WSS Relay 复用 TCP 443，不需要增加公网 TCP 端口；UDP 443 只用于 Caddy HTTP/3，可选但建议开放。

中继流量取决于玩家的游戏、文件和语音流量。P2P 直连成功时不会经过服务器；只有失败回退中继时才消耗服务器带宽。

## 2. 准备配置和密钥

在服务器上克隆仓库并进入部署目录：

```bash
git clone https://github.com/mikease/p2p.git
cd p2p/deploy/docker
cp .env.example .env
```

编辑 `.env`，至少把域名改为自己的真实域名：

```dotenv
VIRTUAL_LAN_DOMAIN=lan.example.com
VIRTUAL_LAN_NETWORK_POLICY=social
```

`VIRTUAL_LAN_NETWORK_POLICY` 决定全局虚拟网络中哪些设备可以互相发现并安装路由：

- `social`（默认且推荐）：同一账号的设备、已成为好友的账号设备、或至少共享一个聊天房间的成员设备可以互访。
- `account`：只允许同一账号下的多台设备互访，适合个人私有部署。
- `all`：所有启用账号的设备都在同一网络，适合完全可信的小团队；不建议用于开放注册服务器。

修改策略后重建 Coordinator。客户端在下一次心跳刷新授权目录，不需要重新创建聊天房间或重启 Wintun。

生成四个互相独立的 256 位随机密钥：

```bash
sh init-secrets.sh
```

脚本不会覆盖已经存在的密钥。它把 `secrets/` 目录设为 `0700`，并把目录内文件设为 `0444`：Compose 的文件型 secret 是只读 bind mount，文件必须可由容器内 UID 65532 读取，而宿主机其他用户仍因无法进入 `0700` 目录而不能读取。`secrets/` 和 `.env` 已被 Git 忽略；不要把它们上传、发送给客户端或写进公开日志。删除 `ticket_secret` 或 `internal_token` 会使现有房间票据失效；`deployment_token` 只为旧版无密码客户端保留，升级时仍建议保留。

新版 Wails 客户端使用用户名和密码公开注册/登录，不再要求普通用户填写部署口令。账号接口按来源地址执行注册和登录速率限制，密码使用 bcrypt 单向保存；`deployment_token` 仅兼容旧客户端，不应再分发给新用户。部署管理员如需排查旧客户端，可在服务器上读取它：

```bash
cat secrets/deployment_token
```

四个密钥都应只留在服务器；尤其不能把 `ticket_secret`、`internal_token` 或 `admin_token` 交给客户端。

## 3. 构建并启动

```bash
docker compose up -d --build
docker compose ps
```

需要 QUIC DATAGRAM 中继时，准备一份与中继域名匹配、链完整且未过期的受信任 TLS 证书和私钥，设置 `.env` 中的 `VIRTUAL_LAN_QUIC_CERT_PATH`、`VIRTUAL_LAN_QUIC_KEY_PATH`、`VIRTUAL_LAN_RELAY_REGION`，再用可选覆盖文件启动：

```bash
docker compose -f compose.yml -f compose.quic.yml up -d --build
```

私钥只读挂载到 Relay 容器，不进入镜像和仓库。不能使用自签名证书：正式客户端会校验证书主机名和系统信任链。QUIC 使用 RFC 9221 DATAGRAM，保留应用现有端到端加密内层，丢包时不在传输层重传。

首次启动时 Caddy 会自动申请 HTTPS 证书。DNS 尚未生效、80/443 被占用或防火墙未开放时，证书申请会失败。查看日志：

```bash
docker compose logs -f --tail=200
```

健康检查：

```bash
curl https://lan.example.com/healthz
curl http://127.0.0.1:18081/healthz
```

正常响应：

```json
{"status":"ok"}
```

还应确认：

```bash
docker compose ps
docker compose logs coordinator --tail=50
docker compose logs stun --tail=50
docker compose logs relay --tail=50
```

Coordinator 和 Relay 应为 `healthy`，STUN 与 Relay 日志应分别显示监听 `:3478`、`:3479`，Relay 还应显示 `WebSocket relay listening on :8081 path=/v1/relay`。宿主机 `127.0.0.1:18081` 只供本机反向代理访问，不应在云安全组中开放。

### 使用 1Panel/OpenResty（已占用 80/443）

如果服务器已有 1Panel OpenResty，使用仓库内的 `compose.openresty.yml` 覆盖文件，不要启动 Caddy。该覆盖文件把 Coordinator 和 Relay HTTP 端口仅发布到宿主机回环地址，同时保留 Coordinator 到 Relay 的 Docker 内网通信：

```bash
docker compose -f compose.yml -f compose.openresty.yml up -d --build coordinator stun relay
```

启用 QUIC 时同时叠加证书覆盖文件：

```bash
docker compose -f compose.yml -f compose.openresty.yml -f compose.quic.yml up -d --build coordinator stun relay
```

Relay 容器会把 WSS 内部端口映射到宿主机回环地址 `127.0.0.1:18081`。在站点 `server {}` 已包含的 `proxy/*.conf` 中加入一个不与现有 `location ^~ /` 冲突的精确路径：

```nginx
location = /v1/relay {
    proxy_pass http://127.0.0.1:18081;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 75s;
    proxy_send_timeout 75s;
}
```

保留原有的 `location ^~ / { proxy_pass http://127.0.0.1:18080; ... }` 给 Coordinator。更新配置后验证并重载：

```bash
docker exec 1Panel-openresty-pd1c /usr/local/openresty/bin/openresty -t
docker exec 1Panel-openresty-pd1c /usr/local/openresty/bin/openresty -s reload
curl http://127.0.0.1:18081/healthz
```

Cloudflare 橙云可以代理这条 WSS 443 连接；`node.shuan.space` 的 STUN/UDP Relay 记录仍应保持“仅 DNS”。

如果 QUIC 与 OpenResty 共用 Certbot 证书，续期部署钩子必须在证书更新后复制/更新容器实际挂载的证书文件、校验并重载 OpenResty，再强制重建 Relay 容器。只执行 `certbot renew` 而不重建 Relay，现有 QUIC 进程仍会继续使用启动时加载的旧证书。

## 4. 客户端地址

所有玩家客户端使用同一组公网地址：

- 协调服务器：`https://lan.example.com`
- STUN：`lan.example.com:3478`
- 中继：`udp://lan.example.com:3479?id=local-udp&region=local,quic://lan.example.com:3480?id=local-quic&region=local,wss://lan.example.com/v1/relay?id=local-wss&region=local`

客户端仍兼容旧式 `host:3479,wss://host/v1/relay`。每个端点可带 `id`、`region`、`priority` 参数；客户端每 5 秒探测，综合 RTT、抖动、探测丢包、传输方式和人工优先级评分，并保留切换余量防止线路抖动。

### 多地区 Relay

每个地区独立部署 Relay，并让它使用同一套票据校验信任关系。地区节点不应复制 Coordinator 的账号数据库；生产环境应让地区 Relay 通过受保护链路访问主 Coordinator 的 `/v1/tickets/introspect`，并使用相同的内部令牌。内省端点不得暴露给普通公网客户端。

例如三个地区可以下发为一条逗号分隔配置（域名仅为格式示例）：

```text
udp://east.relay.example.com:3479?id=east-udp&region=cn-east,
quic://east.relay.example.com:3480?id=east-quic&region=cn-east,
wss://east.relay.example.com/v1/relay?id=east-wss&region=cn-east,
quic://south.relay.example.com:3480?id=south-quic&region=cn-south,
wss://overseas.relay.example.com/v1/relay?id=overseas-wss&region=ap-southeast
```

先逐个地区验证 `/healthz`、UDP 注册确认、QUIC 证书和 WSS Upgrade，再写入正式客户端配置。没有真实部署和监控的占位地址不要放入默认值。

正式客户端会自动使用打包时设置的协调器、STUN、中继和虚拟网卡参数，首次引导只显示欢迎、账号、环境检测和进入大厅。自建发行版应在构建前替换客户端默认地址，不应要求普通用户手工填写网络参数或任何服务器密钥。

## 5. 更新与回滚

更新代码和镜像：

```bash
git pull --ff-only
cd deploy/docker
docker compose build --pull
docker compose up -d
docker image prune
```

Compose 使用固定名称的持久卷，重新创建容器不会删除账号、好友、房间、审计数据和 `coordinator-leases.json` 稳定虚拟 IP 租约。升级到 1.1.1 后请保持 `VIRTUAL_LAN_NETWORK_POLICY=social` 或明确选择其他策略。不要执行 `docker compose down -v`，除非明确要永久删除服务器数据、设备虚拟 IP 和证书。

回滚时切换到已知可用的 Git 提交，再重新构建：

```bash
git checkout <commit>
cd deploy/docker
docker compose up -d --build
```

数据库格式升级目前只保证向前兼容，回滚前应先备份数据卷。

## 6. 备份与恢复

账号、好友、房间、加密聊天信封、文件邀请元数据、稳定虚拟 IP 租约和安全审计位于 `virtual-lan-server-data` 卷。停止协调器后备份可获得一致快照：

```bash
docker compose stop coordinator relay
docker run --rm \
  -v virtual-lan-server-data:/data:ro \
  -v "$PWD":/backup \
  alpine:3.20 sh -c 'tar czf /backup/virtual-lan-data-backup.tgz -C /data .'
docker compose start coordinator relay
```

同时离线备份 `.env`、`secrets/` 和 `virtual-lan-data-backup.tgz`。恢复到空卷：

```bash
docker compose down
docker volume create virtual-lan-server-data
docker run --rm \
  -v virtual-lan-server-data:/data \
  -v "$PWD":/backup:ro \
  alpine:3.20 sh -c 'tar xzf /backup/virtual-lan-data-backup.tgz -C /data'
docker compose up -d
```

备份包含账号和房间元数据，必须按敏感数据加密保存。

## 7. 常用运维

查看资源和日志：

```bash
docker stats
docker compose logs -f relay
docker compose logs -f coordinator
```

重启单个服务：

```bash
docker compose restart relay
```

关闭服务但保留数据：

```bash
docker compose down
```

`VIRTUAL_LAN_RELAY_RATE` 默认是每个登记节点每秒 32 MiB，`VIRTUAL_LAN_RELAY_BURST` 默认 4 MiB。服务器带宽不足时可在 `.env` 中降低；设为 `0` 会关闭节点限速，不建议在公网服务器上这样做。

## 8. 安全要求

- 不要额外把 Coordinator 的容器端口 8080 映射到公网；客户端只通过 Caddy HTTPS 访问。
- `secrets/` 权限应保持为仅部署管理员可读，定期离线备份并建立轮换计划。
- 管理员接口默认只允许从 Docker 内部网络访问。需要管理账号时，使用受控的 SSH 会话进入服务器，再从 Coordinator 容器内部调用；不要修改 Caddyfile 将 `/v1/admin/*` 暴露到公网。
- 定期检查 `coordinator-audit.jsonl`、容器重启次数、磁盘占用、出站流量和证书续期状态。
- 公网开放前仍应验证云安全组、宿主机防火墙、备份恢复和两台真实 Windows 客户端的跨 NAT 直连/中继切换。

## 9. 当前限制

- Docker 镜像包含 Linux amd64/arm64 可构建的 Coordinator、STUN 和 Relay，不包含 Windows 客户端或 Wintun。
- 当前单机 Compose 使用本地持久卷，不支持多 Coordinator 实例共享状态，也没有数据库集群或多中继全局配额。
- STUN 是纯 UDP 服务，没有应用层 Docker healthcheck；应通过日志和外部 STUN 探针检查。Relay 同时提供 HTTP 健康检查，但仍需用两台真实客户端分别验证直连、UDP Relay 与 WSS Relay。
- 本地开发环境没有安装 Docker，因此仓库内已完成 Compose YAML 解析、Linux 交叉编译和 Go 自动化验证，但镜像拉取、实际容器构建与公网证书申请必须在装有 Docker 的 Linux 服务器上完成。

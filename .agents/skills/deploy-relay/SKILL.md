---
name: deploy-relay
description: Deploy, redeploy, or troubleshoot the Artemis relay (artemis-relay) as a Docker container behind Caddy, and point a local or remote Artemis server's relay stanza (中继 / 中继链接 / relay link) at it. Default target is SSH host frp-ali and wss://relay.ijkzen.cn. Also use when relay legs drop, the relay domain returns 502 or blog HTML, or pairing over relay fails.
---

# Artemis 中继部署与本机接入

唯一执行入口是仓库脚本 `scripts/relay/deploy.sh`，配套文件都在 `scripts/relay/`：

| 文件 | 职责 |
| --- | --- |
| `deploy.sh` | 构建、清理旧部署、改 Caddy、起容器、改本机 Server stanza、跑验证的全流程脚本（幂等） |
| `Dockerfile` | `FROM scratch` 静态二进制镜像，`USER 10001:10001` |
| `compose.yaml` | `network_mode: host` + 只读根文件系统 + `cap_drop: ALL` + `restart: unless-stopped` |
| `caddy_configure.py` | 幂等改 Caddyfile：插入/更新 relay 反代、删除退休 matcher/site，花括号平衡与幂等已验证 |
| `probe.go` | 真链路探针（`//go:build ignore`，不进 `go test ./...`/lint 包扫描）：走公网 WSS 经中继建流、跑 pinned TLS 1.3、请求 `/meta` 与带鉴权的 `/api/v1/config` |

协议与运维事实的权威来源：`docs/spec/relay-wire.md`、ADR-0018（`docs/adr/0018-paired-device-sets-the-relay-stanza.md`）。本 skill 只记部署流程与不可从代码一眼看出的现场约束。

## 1. 默认现场（2026-12-25 起）

- **服务器**：SSH 别名 `frp-ali`（`101.200.192.196`，阿里云，Debian 13 x86_64，`~/.ssh/config` 里配置 root + `id_ed25519`）。远端具备 Docker 26 + `docker compose` v2 插件、systemd Caddy、python3、curl。
- **HTTPS 前台是 Caddy**（用户口头常叫 "Candy"）：systemd 服务 `caddy`，配置 `/etc/caddy/Caddyfile`，凭据文件 `/etc/caddy/.env`（AliDNS DNS-01 AccessKey，**不要打印或提交它的内容**）。`*.ijkzen.cn` 泛域名证书自动签发，HTTP 自动跳 HTTPS。
- **公网入口**：`wss://relay.ijkzen.cn`（DNS 已指向 `101.200.192.196`）。Caddy 在 `*.ijkzen.cn` 块内用 `@artemis_relay` / `handle @artemis_relay` 反代到 `127.0.0.1:8789`。
- **远端运行形态**：目录 `/opt/artemis-relay`（`Dockerfile`、`compose.yaml`、`artemis-relay.jsonc`、二进制、`caddy_configure.py`）。容器名与镜像均为 `artemis-relay` / `artemis-relay:local`。因为 `network_mode: host` 且 `listen` 配 `127.0.0.1:8789`，中继端口与 metrics 端口（`127.0.0.1:9090`）**只在宿主机 loopback 监听**，公网只能经 Caddy 443 进入。
- **本机 Server 目录分离（高频踩坑点）**：
  - 桌面 App 托管的 `artemisd` state 目录是 `~/Library/Application Support/artemis/desktop/server`（里面有 `server.json`、`local-token`、`tls/cert.pem`），`relay.json` 身份也在这里。
  - 全局配置 `artemis.jsonc` 在 `~/Library/Application Support/artemis/artemis.jsonc`。
  - 手动跑 `artemisd relay init` **必须显式传 `--state-dir`** 指向运行中 Server 的 state 目录；不传默认写到上层数据目录，`relay_id` 就会和运行中的 Server 对不上。脚本会自动探测 `desktop/server/server.json`。
- **已退役与不相干的邻居**：
  - 旧 `artemis-hub`（Rust，`hub.ijkzen.cn`，反代 8787）已于 2026-12-25 删除：容器/镜像、`/opt/artemis-hub`、Caddy 中 `@artemis_hub` 规则均已清掉。当前 Go 代码没有 hub 组件；本机残留的 `~/Library/Application Support/artemis/hub.json` 是旧时代死文件，不读不写。
  - `chamber.ijkzen.cn`（`openchamber-relay` 注释，8788）属于别的项目；`llm-gateway`、`mini-proxy`、`vaultwarden` 等同机容器也都**不属于本部署**，绝不清理或重启它们，绝不跑全局 `docker system prune` / `docker image prune`。

## 2. 执行分支与完成判据

开工前先确认 SSH 非交互可达：`ssh -o BatchMode=yes frp-ali true`。

在仓库根目录执行 `scripts/relay/deploy.sh`（从其他 cwd 用绝对路径调用也可以）。按需求选分支：

| 需求 | 命令 | 完成判据（脚本内部已强制断言，失败会非零退出） |
| --- | --- | --- |
| 全新部署 / 改代码后重部署 / 同步本机 Server 中继链接（默认） | `./scripts/relay/deploy.sh` | exit 0；输出含 `public HTTPS /v1/connect fingerprint OK`、`relay_connected_servers=1, relay_data_tunnels_up=1`、`relay end-to-end probe OK` |
| 只部署/更新远端中继，不动本机 Server | `./scripts/relay/deploy.sh --skip-local` | exit 0；容器 loopback 健康检查与公网 `/v1/connect` 401 指纹探针通过 |
| 远端中继已在跑且已录入当前 `relay.json` 身份，只需重新给本机 Server 下发 stanza | `./scripts/relay/deploy.sh --local-only` | 同上，外加本机 leg 与端到端流探针通过 |
| 换机器、换域名、换端口、换本机 state 目录 | 加 `--ssh-host` / `--public-url` / `--listen-port` / `--state-dir`（详见 `--help`） | 同上；新机器若需保留其旧 hub 加 `--keep-legacy` |

本地 Server 接入有两种结果，看脚本输出区分：

1. 本机 `artemisd` 正在运行（`server.json` 的 `pid` 存活）：走 `PATCH /api/v1/relay` **热换 leg** 并持久化到全局 `artemis.jsonc`，立即生效，无需重启 App。
2. 本机 `artemisd` 没在运行：脚本把 stanza 原子写入 `artemis.jsonc`（0600）供下次启动读取，**跳过**在线 metrics 与端到端流探针。要证明链路可用，必须先启动本机 Server 再重跑默认命令或 `--local-only`。

## 3. 不可违背的约束（改动脚本前必读）

- **两侧凭据必须同源同步**：`artemisd relay init` 在 `<state-dir>/relay.json` 持久化 `{relay_id, token}`；中继端 `artemis-relay.jsonc` 的 `servers` 只存 `token_hash`（`sha256:` + 64 hex），明文 token 只出现在本机 `relay.json` 和全局 `artemis.jsonc` 中。改了本机身份或换了 state 目录，**必须跑默认完整模式**让两侧一起更新；只跑 `--local-only` 会因 hash 不匹配导致 leg 认证失败。
- **stanzas 键名两种形态**：全局 `artemis.jsonc` 里 `SetRelay` 写的是 snake_case（`relay_id`、`pair_link`）；`PATCH /api/v1/relay` 的 JSON body 用 camelCase（`relayId`、`pairLink`）。两种 decoder 都兼容，但手写/比对时按各自契约写。
- **热换 leg 只能走 API**：运行中的 `artemisd` 只在启动时和收到 `PATCH /api/v1/relay` 时调用 `swapRelay`。直接改 `artemis.jsonc` 的 `relay` 段不会重拨 leg，必须走 PATCH 或重启 `artemisd`。
- **PATCH 200 只代表 leg 已启动，不代表已连上中继**：`serverrelay.Start` 同步校验参数后就 `go leg.run(...)` 异步建连与重连，外层 WSS 拨号不在 PATCH 请求里阻塞等待。远端连不上时 PATCH 照样返回 200、写入 `artemis.jsonc`，随后表现为 `artemisd.log` 反复打 `serverrelay: leg down, reconnecting` 且 `relay_connected_servers` 为 0。所以最终判据永远是 leg 指标与端到端流探针，不是 PATCH 的状态码。
- **非 root 容器读配置的属主规则**：容器内进程是 UID/GID `10001:10001`，`artemis-relay.jsonc` 通过单文件只读 bind-mount 挂到 `/etc/artemis-relay/artemis-relay.jsonc`。宿主机上它必须 `chown 10001:10001` 且 `chmod 0600`——若属主是 `root:root` 0600，容器内直接 permission denied 起不来。
- **单文件 bind-mount 的 inode 陷阱**：单文件挂载绑定的是挂载时刻的 inode。用写临时文件再 `mv` 的方式替换 `artemis-relay.jsonc` 后，`docker compose restart` 或 `docker compose up -d`（不重建容器时）仍读旧 inode。改配置后必须 `docker compose up -d --force-recreate`（脚本每次部署都这么做）。
- **SSH/stdin 吞噬陷阱**：在 `ssh host bash -s <<EOF` 里跑不带 `-T` 的 `docker compose run`（或任何读 stdin 的子命令），会把 heredoc 后半截脚本吞进容器 stdin，造成远端提前 EOF、后续 `docker compose up` 根本没执行而报 502。`deploy.sh` 因此把远端脚本落盘成临时 `.sh` 文件执行，并给 `docker compose run` 加 `-T </dev/null`；新增远端命令时保持这一纪律。
- **容器与 TLS 边界**：
  - `network_mode: host` 仅支持 Linux 远端（脚本会拒绝非 Linux）；relay 在 Caddy 后终止 HTTP（配置里不写 `tls`），`trusted_proxies` 只信 `127.0.0.1/32` 与 `::1/128`，从 Caddy 的 `X-Forwarded-For` 取真实客户端 IP 做限流。
  - `artemis-relay` 所有 `/v1/*` 请求都要求 `X-Artemis-Relay-Version: 1`、子协议 `artemis-relay.v1`，且**携带 `Origin` 头一律 403 `relay_origin_refused`**（只允许原生客户端）。curl 默认不带 `Origin`，不要在验证时加 `-H "Origin: ..."`。
  - relay 只看密文：内层 TLS 1.3 固定 pin 服务器证书指纹，外层 `wss://` 证书走系统 CA 校验（从不 pin 外层证书，换证书不影响配对）。
- **凭据卫生**：明文 server `token`、`local-token`、配对 `code`/ticket 绝不进命令行参数（`ps` 可见）、不进日志、不贴进对话。脚本统一用 0700 临时目录里的 0600 文件、curl `-K` 配置文件，以及子进程环境变量 `ARTEMIS_RELAY_TICKET` 传递，并由 EXIT trap 清理。

## 4. 独立复核（不轻信脚本自报时的手工验证清单）

脚本全绿后如需独立复核，按顺序做（全部是只读/无状态副作用，除了第 5 条会铸一个 5 分钟未领取的 pair 码，不调用 claim 就不会产生设备记录，到期自动失效）：

1. **远端容器与端口面**：
   `ssh frp-ali 'docker ps --filter name=artemis-relay; ss -tlnp | grep -E "8789|9090"'`
   预期：容器 Up；`8789` 和 `9090` 都只绑 `127.0.0.1`，**没有** `0.0.0.0:8789`。
2. **公网健康检查（不加 `-k`，同时验证 Let's Encrypt 证书链）**：
   `curl -fsS https://relay.ijkzen.cn/healthz` 输出精确为 `ok`；`curl -fsS https://relay.ijkzen.cn/readyz` 返回 200。
3. **防伪指纹探针（区分“真 relay 应答”与“Caddy 兜底到 Hugo 博客/502”）**：
   ```sh
   curl -sS -w '\n%{http_code}\n' \
     -H 'X-Artemis-Relay-Version: 1' \
     -H 'Sec-WebSocket-Protocol: artemis-relay.v1' \
     https://relay.ijkzen.cn/v1/connect
   ```
   预期：HTTP `401`，JSON body 的 `"code"` 为 `"relay_ticket_invalid"`。
4. **leg 与隧道指标**（metrics 只在服务器 loopback；按 RLY-8 指标无 `relay_id` label，`/healthz`/`/readyz` 无细节）：
   `ssh frp-ali "curl -s http://127.0.0.1:9090/metrics | grep -E '^relay_(connected_servers|data_tunnels_up|active_streams) '"`
   预期：`relay_connected_servers 1`、`relay_data_tunnels_up 1`、空闲时 `relay_active_streams 0`。本机侧日志（`<state-dir>/logs/artemisd.log`）应有 `serverrelay: leg live` 且无连续 `leg down`。
5. **手动跑一次真链路探针（验证已在本机接入的中继）**：
   从 `server.json` 取 `endpoint` 和 `fingerprint`，用 `local-token` 调 `POST <endpoint>/api/v1/pair`（body `{"link":"relay"}`）拿到 `code`，再：
   ```sh
   ARTEMIS_RELAY_TICKET="<code>" go run ./scripts/relay/probe.go \
     -relay-url wss://relay.ijkzen.cn -relay-id <rly_...> \
     -pin <sha256:...> -token-file "<state-dir>/local-token"
   ```
   预期输出 `relay end-to-end probe OK ...`，随后第 4 条的 `relay_active_streams` 回到 `0`。

## 5. 排障速查

| 现象 | 最可能原因 | 处理 |
| --- | --- | --- |
| `https://relay.ijkzen.cn/healthz` 返回 502 | 容器没起或不在监听 `127.0.0.1:8789`（检查是否被 stdin 吞噬跳过了 `up`） | `ssh frp-ali 'cd /opt/artemis-relay && docker compose ps && docker compose logs --tail=40 artemis-relay'`，修复后重跑 `deploy.sh` |
| 请求 `/healthz` 返回 404/HTML 或 `/v1/connect` 不返回 JSON 401 | Caddy 没匹配到 `relay.ijkzen.cn` host 规则，落到 `*.ijkzen.cn` 的 blog `file_server` 兜底 | 检查 `/etc/caddy/Caddyfile` 的 `@artemis_relay` handle 是否在 `*.ijkzen.cn` 块内、`caddy validate` 后是否 reload（优先直接重跑脚本修配置） |
| `/v1/connect` 返回 426 `relay_version_unsupported` | 没带 `X-Artemis-Relay-Version: 1`（属正常协议拒绝） | 手工验证带上该头；正常客户端 SDK 自动携带 |
| 容器反复重启 / 日志报 `open /etc/artemis-relay/artemis-relay.jsonc: permission denied` | 配置文件属主不是 `10001:10001` | `ssh frp-ali 'chown 10001:10001 /opt/artemis-relay/artemis-relay.jsonc && cd /opt/artemis-relay && docker compose up -d --force-recreate'` |
| 容器健康但 `relay_connected_servers` 为 0，日志或 `docker logs` 有鉴权失败 | 本机 `artemis.jsonc` 的 `token`/`relay_id` 与中继端 `servers[].token_hash`/`relay_id` 不一致（例如换了 state-dir） | 跑完整默认 `./scripts/relay/deploy.sh` 同步两侧；**不要**只跑 `--local-only` |
| PATCH 返回 200，但 `relay_connected_servers` 一直为 0 | 外层 `wss://relay.ijkzen.cn` 从本机连不上（代理/DNS/证书/Caddy 异常），leg 在后台异步重连 | 先在 Mac 上跑第 4 节第 2、3 步确认公网 WSS 入口可达；查 `<state-dir>/logs/artemisd.log` 的 `leg down, reconnecting` 错误字段；注意系统代理是否放行 `wss://` 出站 |
| `PATCH /api/v1/relay` 返回 `503 relay_unavailable` | `UpdateRelay` 已校验过 URL/ID/token，走到这里多为 `startRelayLeg` 同步参数异常（如 Server 自身监听/状态未就绪）或 server 正在关闭 | 看响应 `message` 里的 `relay leg unavailable` 后缀与 `<state-dir>/logs/artemisd.log`；确认本机 Server 主 API 正常后再 PATCH |
| 配对走直连、不生成中继链接 | `pair_link` 被设成 `direct` 或 stanza 不完整 | 用 `--pair-link auto`（默认）重跑 `./scripts/relay/deploy.sh`；确认 `/meta` 的 `capabilities` 含 `"relay"` |

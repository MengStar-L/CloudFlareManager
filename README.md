<p align="center">
  <img src="./assets/logo.svg" width="96" alt="CloudFlareManager logo">
</p>

<h1 align="center">CloudFlareManager</h1>

<p align="center">
  <strong>把多个 Cloudflare 账号的 R2、D1 与 Workers AI，收进一个安静、清晰的私人控制台。</strong>
</p>

<p align="center">
  <img alt="Latest release" src="https://img.shields.io/github/v/release/MengStar-L/CloudFlareManager?style=for-the-badge&label=Release&color=c13b2a">
  <img alt="Linux" src="https://img.shields.io/badge/Linux-systemd-34495e?style=for-the-badge&logo=linux&logoColor=white">
  <img alt="Architecture" src="https://img.shields.io/badge/Arch-amd64%20%7C%20arm64%20%7C%20armv7-2563eb?style=for-the-badge">
  <img alt="Go" src="https://img.shields.io/badge/Go-1.26-00ADD8?style=for-the-badge&logo=go&logoColor=white">
  <img alt="React" src="https://img.shields.io/badge/React-19-087EA4?style=for-the-badge&logo=react&logoColor=white">
  <img alt="License" src="https://img.shields.io/badge/License-Apache--2.0-8a6122?style=for-the-badge">
</p>

<p align="center">
  <a href="#快速部署">快速部署</a>
  ·
  <a href="#功能特性">功能特性</a>
  ·
  <a href="#api-token-权限">API Token 权限</a>
  ·
  <a href="#配置说明">配置说明</a>
  ·
  <a href="#软件内更新">软件内更新</a>
  ·
  <a href="#常见问题">常见问题</a>
</p>

---

CloudFlareManager（服务名 `cf-r2-manager`）是一个适合长期运行在私人 Linux 服务器上的 Cloudflare 自托管控制台。它把多个 Cloudflare 账号的 **R2 对象存储**聚合成一个统一的存储阵列，通过标准 **S3 / WebDAV 协议**对外提供服务；同时内置 **D1 数据库工作台**、**Workers AI 网关**、访问密钥管理与完整的任务审计。

前端控制台、后台任务与协议网关都编译在同一个二进制里。服务器上只需要一个 systemd 服务，日常升级直接在网页里点一下完成。

## 功能特性

| R2 存储阵列 | D1 工作台 | Workers AI |
| --- | --- | --- |
| 跨账号统一对象索引、桶用量与免费额度总览、应用内建桶、接管扫描、孤儿清理与再均衡 | SQL 控制台（语法高亮）、表数据浏览、慢查询分析、一键备份到 R2 | Playground、模型目录、用量与 Neuron 估算、请求日志、AI Gateway 管理 |

| 协议前端 | 访问密钥 | 安全与审计 |
| --- | --- | --- |
| S3 SigV4（含预签名 URL、分片上传）与 WebDAV（含锁），可直接对接 rclone、备份工具与网盘挂载 | S3 / WebDAV / AI 三类凭据的签发、轮换、撤销与记录清理 | 主密钥加密存储 Cloudflare 凭据，管理密码 + CSRF 防护，全量审计事件，systemd 沙箱加固 |

> 存储阵列语义：只有被"纳入阵列"的桶才由本程序接管调度；账号里的其他桶仅展示名称、用量与状态，不会被读写。

## 快速部署

开始前请准备：

- 一台使用 systemd 的 Linux 服务器（amd64 / arm64 / armv7）。
- 一个 Cloudflare 账号，以及按下文 [API Token 权限](#api-token-权限) 创建的令牌。
- root 或 sudo 权限。

执行下面的命令：

```bash
curl --proto '=https' --tlsv1.2 -fsSL \
  https://github.com/MengStar-L/CloudFlareManager/releases/latest/download/install-linux.sh \
  -o /tmp/install-cfm.sh && \
sudo sh /tmp/install-cfm.sh
```

安装器会识别架构、下载稳定版、校验 SHA-256、创建服务用户和注册 systemd 服务。首次安装时输入至少 12 字节的管理员密码。新安装默认只在本机提供服务。远程管理可在自己的电脑上运行下面的命令，再打开 `http://127.0.0.1:14325`。

```sh
ssh -N -L 14325:127.0.0.1:14325 用户名@服务器地址
```

需要长期远程访问时，在服务器上配置 HTTPS 反向代理，正确设置 `trusted_proxies` 并让代理覆盖 `X-Forwarded-Proto`。只有在受控网络中确实需要监听全部 IPv4 网卡时才在首次安装时加 `--remote`。该开关不会配置 TLS。已有配置文件保持原样，升级前请核对 `listeners.http`。安装方式和恢复步骤见 [运维手册](./docs/operations.md)。

默认目录与端口如下：

```text
/opt/CloudFlareManager/
├── cf-r2-manager     程序本体（自升级时原地替换）
├── config.yaml       配置文件
└── data/             数据库、主密钥与临时文件

14325  管理控制台、S3、WebDAV 与 Workers AI 统一入口
14329  Prometheus 指标（仅本机）
```

无人值守安装可用 `--password`，命令行参数可能出现在历史记录或进程列表中。交互安装请在提示时输入密码。安装中断后可运行 `sudo -u cf-r2-manager cf-r2-manager init --check` 查看状态，空库可重新运行安装器，已有管理员的实例会跳过初始化。

### 完成首次初始化

1. 通过本机地址、SSH 隧道或已配置的 HTTPS 地址打开控制台，用安装时设置的管理员密码登录。
2. 进入「账号」页添加 Cloudflare 账号（Account ID + API Token）。默认启用「使用 API Token 自动配置 R2」，无需另填 R2 ID 和 Key；保存后会自动检测各项能力。
3. 进入「R2 存储 → 物理桶」，从自动列出的真实桶中选择「纳入阵列」，或直接在页面里新建存储桶。
4. 进入「访问密钥」签发 S3 / WebDAV / AI 凭据。只需浏览、下载的 S3 或 WebDAV 客户端可选「只读」。每个 WebDAV 凭据使用独立挂载，管理员可通过文件管理页放入文件。三类客户端都连接面板使用的 `14325` 端口；AI Base URL 在地址末尾加 `/v1`。

> 建议参考 [`packaging/nginx`](./packaging/nginx) / [`packaging/caddy`](./packaging/caddy) 为统一入口配置 HTTPS。S3 签名依赖原始 Host，反向代理不得改写 Host。

## API Token 权限

在 Cloudflare 创建自定义 Token 时勾选（用户级或账户级 Token 均支持）：

| 权限（Account 级） | 级别 | 支撑的功能 |
| --- | --- | --- |
| Workers R2 Storage | **Edit** | 桶列表、应用内建桶（只读功能仅需 Read） |
| D1 | **Edit** | 建库 / 删库 / SQL / 备份 / 恢复 |
| Workers AI | **Read + Edit** | 模型目录与推理 |
| AI Gateway | **Read + Edit** | Gateway 管理与日志 |
| Account Analytics | **Read** | 桶用量与免费额度统计 |

R2 的对象读写走 S3 协议。默认从已验证的 API Token 获取 Token ID 作为 Access Key ID，并按 Cloudflare 规则计算 Secret Access Key。自动模式下更新 API Token 会同步更新 R2 凭证；Token 验证失败时不会保存本次更改。生成密钥不等于获得权限，Token 仍须有对应桶的对象读写权限。

也可关闭「使用 API Token 自动配置 R2」，另在 **R2 → Manage R2 API Tokens** 创建独立密钥（Object Read & Write）。已有账号升级后保留原模式，可在「更新账号凭证」中开启自动配置，API Token 留空时使用已保存的 Token。请勿混用同一条令牌重置前后的 Token 与 R2 Secret Key。

## 配置说明

配置文件默认位于 `/opt/CloudFlareManager/config.yaml`，改动后 `sudo systemctl restart cf-r2-manager` 生效。常用项：

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `listeners.http` | `127.0.0.1:14325` | 面板、S3、WebDAV 与 AI 的统一监听地址 |
| `data_dir` | `/opt/CloudFlareManager/data` | 数据库、主密钥与临时文件 |
| `r2.storage_soft_limit_bytes` | `9000000000` | 阵列写入软限额（默认 9 GB，贴合免费层） |
| `r2.account_storage_soft_limit_bytes` | `9000000000` | 单个 Cloudflare 账号的总存储软限额（纳管桶、未纳管桶与预留之和） |
| `r2.upload_chunk_bytes` | `67108864` | 单次大 PUT 和再均衡按块转发，每路默认 64 MiB，最小 5 MiB |
| `r2.max_part_bytes` | `5368709120` | 客户端自行分片时单片上限，默认 5 GiB |
| `r2.staging_budget_bytes` | `8589934592` | 同一服务内所有暂存文件共用的预算，默认 8 GiB |
| `r2.min_free_bytes` | `268435456` | 暂存目录所在分区保留的可用空间，默认 256 MiB |
| `r2.logical_bucket` | `storage` | S3/WebDAV 对外暴露的逻辑桶名 |

完整字段见 [`docs/configuration.md`](./docs/configuration.md)。

从旧版本升级时，未配置 `listeners.http` 会自动继承原 `listeners.admin`。原 `listeners.s3`、`listeners.webdav` 和 `listeners.ai` 不再启动，现有客户端需把 endpoint 改为面板地址；WebDAV 使用根地址，AI 使用 `<面板地址>/v1`。

## 软件内更新

在「软件更新」页检查 GitHub Release 并选择「更新并重启」。更新前应备份数据库、主密钥和配置，特别是包含数据库迁移的版本。

1. 下载当前平台的二进制并校验 SHA-256。
2. 暂停接收新业务请求和任务，最多等待 90 秒。仍有传输或任务未完成时取消替换，恢复接收请求。
3. 保留旧程序为 `.old`，启动新程序。若新程序返回启动错误，尝试恢复旧程序。该步骤不会回退数据库。
4. 页面等到 `/healthz` 返回目标版本且 `/readyz` 就绪后刷新。

发布新版本只需推送一个 `v*` 标签，GitHub Actions 会自动构建三个架构的产物并发布 Release。

## 备份

需要备份的只有 `/opt/CloudFlareManager/data` 目录（SQLite 数据库 + 主密钥）与 `config.yaml`。也可以使用内置命令做数据库快照：

```bash
sudo -u cf-r2-manager cf-r2-manager backup \
  --config /opt/CloudFlareManager/config.yaml \
  --output /opt/CloudFlareManager/data/backups/manager-$(date +%F).db
```

## 本地开发

需要 Go 1.26+、Node.js 22+。

```bash
make web    # 构建前端（嵌入二进制）
make test   # 全量测试
make build  # 产出 bin/cf-r2-manager

bin/cf-r2-manager init --config ./config.example.yaml
bin/cf-r2-manager server --config ./config.example.yaml
```

浏览器回归使用已安装的 Chrome，可通过 `CHROME_PATH` 指定可执行文件。前端构建完毕后运行 `npm test --prefix web`。详见 [24 项修改和验证清单](./docs/review-fixes.md)。

前端热更新开发可用 `npm run dev --prefix web`（代理目标可用 `web/.env.local` 中的 `CF_R2_MANAGER_BACKEND` 覆盖）。

## 常见问题

<details>
<summary><strong>添加账号后能力检测显示 Unauthorized？</strong></summary>

多数是 Token 类型或权限问题。本程序同时支持用户级与账户级 API Token；若个别能力标红，对照 <a href="#api-token-权限">权限表</a> 补齐后，在「账号」页点 🛡「重新检测能力」即可，无需删除重加。
</details>

<details>
<summary><strong>「纳入阵列」会动我桶里的数据吗？</strong></summary>

不会写入或删除。纳入阵列 = 本地登记 + 接管扫描（把已有对象读入索引）。「移出阵列」也只解除本地登记，Cloudflare 中的桶与对象原样保留。真正的对象写入只发生在你通过 S3/WebDAV 接口主动操作时。
</details>

<details>
<summary><strong>自动更新失败了怎么办？</strong></summary>

下载或校验失败时保留原程序。若页面未确认目标版本，先用 `journalctl -u cf-r2-manager` 和 `/healthz` 核对启动与回滚结果。遇到系统断电、进程崩溃或不兼容的数据库变更时，请按 [运维手册](./docs/operations.md) 停服并检查升级前备份。
</details>

<details>
<summary><strong>可以安装到其他目录或端口吗？</strong></summary>

可以。安装时使用 <code>--install-dir</code> 与 <code>--port</code> 参数；已安装的实例直接修改 <code>config.yaml</code> 中的监听地址后重启服务。
</details>

<details>
<summary><strong>Cloudflare 凭据如何保存？</strong></summary>

API Token 与 R2 密钥使用服务器上的 32 字节主密钥（<code>data/master.key</code>，权限 0600）加密后写入 SQLite。请妥善备份主密钥——丢失后凭据无法解密，需要重新录入。
</details>

## 更多文档

- [完整配置字段](./docs/configuration.md)
- [HTTP API](./docs/api.md)
- [运维、备份与恢复](./docs/operations.md)
- [安全模型](./docs/security.md)
- [最新稳定版本](https://github.com/MengStar-L/CloudFlareManager/releases/latest)

---

<p align="center">
  <sub>Apache-2.0 · 让每个 Cloudflare 账号各司其职，让所有资源在一个地方安静地就位。</sub>
</p>

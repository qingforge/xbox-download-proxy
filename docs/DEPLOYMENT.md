# Xbox Download Proxy 部署、隔离复测、升级与回退手册

[全网 DNS 模式、独立解析与 RouterOS 离线部署](DNS-PREFERENCE.md)

> **重要操作红线**：本文档用于本地 Docker / Linux 容器、NAS 可选扩展服务及未来经批准后的 RouterOS v7 隔离测试环境操作指导。**未经明确书面授权，严禁连接或修改现网生产 RouterOS 设备，严禁接管现网 53 端口 DNS、共享策略路由或日常 Xbox 游戏下载流量。**

---

## 1. 支持环境与安全基线

| 项目 | 规范要求 |
| --- | --- |
| 处理器架构 | `linux/amd64` (`x86_64`)、`linux/arm64` (`aarch64`) |
| 运行组件 | 非特权核心容器、内嵌网页、可选扩展服务。按需在管理电脑配置[地址库更新](NODE-SELECTION.md)。 |
| 容器最小权限 | `privileged=false`、`USER 65534:65534`、`cap_drop: [ALL]`、`no-new-privileges`、`read_only: true`、显式挂载可写 `/state` 卷 |
| 内存限制 | RouterOS `memory-high=134217728` (`128 MiB`)、`memory-max=268435456` (`256 MiB`)；进程内默认 `GOMEMLIMIT=86MiB`（可通过环境变量调整） |
| 控制模式安全 | `XBOX_DOWNLOAD_PROXY_DASHBOARD=control` 采用**失败关闭（Fail-Closed）**策略，必须同时配置 `XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN`（建议 `>=16` 字符随机凭据），否则一切管理写请求返回 `403` |
| 健康检查 | 核心执行 `/xbox-download-proxy -check`（校验 `/healthz`、配置存储与已启用 DNS 沙盒 UDP 监听）；扩展执行 `/xbox-download-proxy-ext -check` |

---

## 2. 环境变量参考

### 2.1 核心服务 (`xbox-download-proxy`)

| 环境变量 | 必填 | 示例 / 默认值 | 说明 |
| --- | --- | --- | --- |
| `XBOX_DOWNLOAD_PROXY_LISTEN` | 是 | `172.24.8.2:18080` | 代理监听的私网/环回 IPv4 与非特权端口（`>=1024`） |
| `XBOX_DOWNLOAD_PROXY_CLIENT` | 是 | `192.168.50.17` | 唯一允许访问的客户端私网 IPv4（按真实 TCP 对端校验，前端禁配共享 SNAT） |
| `XBOX_DOWNLOAD_PROXY_SOURCES` | 否 | `172.24.8.3,172.24.8.4,172.24.8.5` | 留空为默认出口（`direct`）；1 个地址为指定单线；2～8 个地址启用多线自动择优 |
| `XBOX_DOWNLOAD_PROXY_LINE_LABELS` | 否 | `中国电信,中国联通,中国移动` | 与线路数一致的初始显示标签（选路只认稳定线路 ID，不依赖标签文字） |
| `XBOX_DOWNLOAD_PROXY_DASHBOARD` | 否 | `0` | `0` 关闭网页；`1` 只读监控；`control` 受控管理台（须配令牌） |
| `XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN` | 条件 | 随机高熵令牌 | `control` 模式下启用管理员写权限必填 |
| `XBOX_DOWNLOAD_PROXY_OPERATOR_TOKEN` | 否 | 留空 | 操作员令牌（允许暂停/恢复、测速、刷新 DNS 缓存、临时优先选线） |
| `XBOX_DOWNLOAD_PROXY_VIEWER_TOKEN` | 否 | 留空 | 只读观察员令牌（配置令牌后读取管理接口同样校验身份） |
| `XBOX_DOWNLOAD_PROXY_PERSIST` | 否 | `0` | 设为 `1` 时启用 `/state/settings.json` 与干净 `.prev` 双快照持久化，重启自动恢复配置与 DNS 沙盒监听 |
| `XBOX_DOWNLOAD_PROXY_STATE` | 否 | `/state/settings.json` | 自定义持久化配置文件路径（支持传入已挂载目录自动拼接 `settings.json`） |
| `XBOX_DOWNLOAD_PROXY_MGMT_LISTEN` | 否 | `172.24.8.2:18443` | 可选独立 TLS 1.2+ 管理监听地址（支持自签生成或指定 `XBOX_DOWNLOAD_PROXY_MGMT_CERT` / `_KEY` 及热轮换） |
| `XBOX_DOWNLOAD_PROXY_MGMT_ONLY_TLS` | 否 | `0` | 设为 `1` 时强制仅允许通过 TLS 管理端口访问网页与管理 API |
| `XBOX_DOWNLOAD_PROXY_EXT_URL` | 否 | `http://192.168.50.10:18081` | **部署层锁定**的可选远程扩展服务地址（网页禁止改写该地址以防止 SSRF） |
| `XBOX_DOWNLOAD_PROXY_EXT_TOKEN` | 否 | 留空 | 核心调用远程扩展服务的 Bearer 鉴权令牌 |
| `XBOX_DOWNLOAD_PROXY_EXT_EMBED` | 否 | `0` | 仅限内存充裕的 Linux/NAS 单容器场景设为 `1` 内嵌扩展；**RouterOS 核心容器严禁开启** |
| `XBOX_DOWNLOAD_PROXY_RESOLVERS` | 否 | `223.5.5.5,119.29.29.29` | 两个不同的公网 IPv4 解析服务器 |

---

## 3. 可重现离线构建、打包与本地回退

### 3.1 离线双架构构建与 CA 证书包强校验

版本号统一由仓库根目录 `VERSION` 文件驱动。完全离线环境可通过 `XBOX_CA_BUNDLE` 与 `XBOX_CA_SHA256` 指定本地已核验的根证书包（缺证书包或 SHA-256 不匹配时构建立即失败退出，绝不打入空信任库）：

```sh
# 1. 构建全部 6 个双架构静态二进制 + linux/amd64 与 linux/arm64 镜像归档 + dist/deploy.html
XBOX_CA_BUNDLE=/etc/ssl/cert.pem \
XBOX_CA_SHA256="$(shasum -a 256 /etc/ssl/cert.pem | awk '{print $1}')" \
./build.sh

# 2. 生成离线部署包：
# - 正式干净提交：python3 -B deploy/kit.py（工作树存在未提交改动时默认拒绝打包，严禁混入旧 HEAD 源码）
# - 本地候选开发快照：python3 -B deploy/kit.py --snapshot-dev（打包当前精确工作树并生成 SOURCE-MANIFEST.sha256）
```

### 3.2 Docker / Linux 安装与受控回退

```sh
# 启动只读监测实例
./deploy/install.sh --offline --dashboard

# 启动带持久化与鉴权的受控管理实例
export XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN="$(openssl rand -hex 24)"
./deploy/install.sh --offline --control

# 若新版本健康检查失败或验证异常，一键回退至上一正常版本镜像归档并保留 /state 配置
./deploy/install.sh --control --rollback releases/v1.0.0-rc.1/xbox-download-proxy-v1.0.0-rc.1-arm64.tar
```

---

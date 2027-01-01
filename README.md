# Xbox Download Proxy · 单线与多线游戏下载加速系统

面向获准公共游戏下载域名的轻量级、容器化显式 HTTP 下载代理与内嵌网页管理平台。支持默认出口、指定单线出口，或在 Linux 与 RouterOS v7 上配置 2 至 8 条独立宽带出口自动择优，具备请求内同线多节点重试、四级故障隔离、分段完整性续传、事务化配置与单线 DNS 优选，以及可选扩展服务。

## RouterOS 一键安装

[安装命令](https://github.com/qingforge/xbox-download-proxy/releases/latest/download/install.txt) · [卸载命令](https://github.com/qingforge/xbox-download-proxy/releases/latest/download/uninstall.txt) · [离线双架构安装包](https://github.com/qingforge/xbox-download-proxy/releases/latest/download/Xbox-Download-Proxy-offline.zip)

先核对下方安装条件。在 RouterOS 终端粘贴 install.txt 内的一行命令，路由器会自动选择 x86_64 或 arm64 镜像。单线新装默认仅测速，不开启自启。安装已包含管理连接。登录后从主导航进入「RouterOS 管理」，或在「多线出口」查看网关状态，管理容器自启、测试访问、禁用的转发规则和在线升级。已有试点请勿覆盖安装。

[RouterOS 从零安装](docs/ROUTEROS-FRESH.md) · [全网 DNS 三种模式与 RouterOS 安装](docs/DNS-PREFERENCE.md) · [跨域名优选与 RouterOS 网页写入](docs/CROSS-POOL-ROUTEROS.md) · [技术架构](docs/ARCHITECTURE.md) · [历史功能矩阵](docs/FEATURE-MATRIX.md) · [部署与回退手册](docs/DEPLOYMENT.md) · [本地隔离验收](docs/DNS-VALIDATION.md) · [历史测试报告](docs/TEST-REPORT.md) · [开发指南](docs/DEVELOPMENT.md) · [English](README.en.md)

> **安全边界声明**：下载接口校验唯一许可客户端 IP。DNS 优选默认仅监听容器回环，外部服务按可信内网范围开放，所有终端共享同一套域名策略。核心容器以非特权只读模式（`USER 65534:65534`、`read-only`、`cap-drop ALL`）运行，不安装客户端根证书、不修改路由器主路由表或现网 53 端口 DNS、不接受 `CONNECT` 隧道、凭据头或非白名单站点请求。普通 HTTP 下载不提供源站身份认证，不能替代厂商软件包签名校验。

在「DNS 优选」切换独立 DNS、条件转发或仅测速模式。默认不自动下载，按域名选择有成绩的健康地址，无成绩时按连接耗时排序。可选每日下载复测，启用后只返回有合格成绩的节点。服务停机回退需单独配置上游入口，离线助手默认不改现网。

进入「测速中心」，选择「全部测试」或「按组测试」。点「统一筛选全部地址组」批量选择省份、城市和节点运营商，也能逐组调整。点「保存测速配置」后，刷新或重新登录即可恢复。新建任务默认单线，已保存配置按原出口恢复。默认对每个下载域名的前三名分别追加三次采样，按中位数择优。支持查看分级冷却、验证推荐节点的实际下载命中，并比较整体与传输速度。选定出口和采样次数后核对流量预览。确认后自动分批，实时显示各域名最快地址。微软商店及缺少可靠测试文件的域名只检查响应。部分域名使用公开包首块，IPv6 地址仅展示。点击节点表中的各出口结果可查看失败原因。[查看测速、应用和定时更新说明](docs/NODE-SELECTION.md)。

## 参考来源与许可

感谢 skydevil88 的 [Xbox下载助手（skydevil88/XboxDownload）](https://github.com/skydevil88/XboxDownload)（参考版本 [v3.0.3](https://github.com/skydevil88/XboxDownload/tree/b7d140782705f39cfbc06732916933298bc70e35)）。本项目使用 Go 标准库与零外部 CDN 的内嵌网页独立实现四组件架构、多线动态调度、内容校验与分段补偿，未复制或打包原项目程序、源码或私有地址列表。

本项目以 [MIT + NO CLAUDE 1.0](LICENSE) 许可发布，详见 [第三方声明](NOTICE)。

## 运行组件

1. **核心服务 (`xbox-download-proxy`)**：独立运行于 RouterOS v7 或 Linux 容器（内存硬上限 `256 MiB`，实测空闲堆 `< 1 MiB`），负责 1～8 线调度、请求内同线换节点、四级故障隔离、流中分段补偿、13 游戏平台规则、单线 DNS 优选与配置持久化。
2. **内嵌网页管理平台 (`dashboard.html`)**：编译期嵌入核心二进制，完全离线加载，提供域名优选、节点库、测速中心、下载监测和系统设置五个入口。新增界面以简体中文为主，保留原有语言选项、明暗主题、差异预览、历史版本回滚与移动端 `390px` 自适应布局。
3. **可选扩展服务** 提供规则管理、下载历史、授权节点分享和升级计划。定时更新使用独立的[同步脚本](scripts/sync-node-catalog.py)。

## 部署边界

新配置默认关闭自动测速和面向局域网的域名解析监听。Docker 安装脚本的控制模式使用独立的 [本机加密管理页](https://127.0.0.1:18443/dashboard/)，下载端口仍为 18080。首次使用前须通过可信通道核验管理证书。回退归档需要同目录下可信的 `SHA256SUMS`，建议按版本分别存放。

## 本机快速启动与回退

当前仓库权威版本号定义于 [VERSION](VERSION)（当前候选版 `v1.2.1`）。

```sh
# 在解压后的完整离线包中核对源文件、程序、证书与两种架构的镜像
python3 -B deploy/verify_offline.py

# 1. 从随包镜像启动本机只读监测网页
./deploy/install.sh --offline --dashboard

# 2. 启动完整受控网页管理台（控制模式采用失败关闭策略，必须设置 >=16 字符管理员令牌）
export XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN="$(openssl rand -hex 24)"
./deploy/install.sh --offline --control

# 3. 故障快速回退至指定历史镜像归档并保留 /state 配置
./deploy/install.sh --control --rollback releases/v1.2.1/xbox-download-proxy-v1.2.1-arm64.tar
```

| 常用环境变量 | 示例 | 说明 |
|---|---|---|
| `XBOX_DOWNLOAD_PROXY_LISTEN` | `172.24.8.2:18080` | 代理监听的本机私网/环回 IPv4 与非特权端口（`>=1024`） |
| `XBOX_DOWNLOAD_PROXY_CLIENT` | `192.168.50.17` | 允许访问的单个客户端私网 IPv4（按真实 TCP 对端校验） |
| `XBOX_DOWNLOAD_PROXY_SOURCES` | `172.24.8.3,172.24.8.4,172.24.8.5` | 留空为默认单线；1 个为指定单线；2～8 个为多线自动择优 |
| `XBOX_DOWNLOAD_PROXY_DASHBOARD` | `0` / `1` / `control` | 关闭网页 / 只读监测页 / 受控管理台（`control` 须配管理员令牌） |
| `XBOX_DOWNLOAD_PROXY_PERSIST` | `1` | 启用 `/state/settings.json` 与干净 `.prev` 双快照配置持久化 |
| `XBOX_DOWNLOAD_PROXY_MGMT_LISTEN` | `172.24.8.2:18443` | 可选独立 TLS 1.2+ 管理监听入口（支持证书热轮换） |
| `XBOX_DOWNLOAD_PROXY_EXT_URL` | `http://192.168.50.10:18081` | 部署层锁定的可选远程扩展服务地址 |

完整 Linux 主机多线配置、RouterOS v7 SSH / WinBox 离线部署助手（`dist/deploy.html`）、回退步骤详见 [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)。

## 离线自动化验证

```sh
# 一键运行默认离线全量回归（历史基线 + go vet + 覆盖率 + 三档内存 12 轮乱序 -race + 前端校验 + 打包/CA 校验 + 120s 浸泡）
XBOX_VERIFY_SOAK=120s sh scripts/verify-all.sh

# 离线构建双架构镜像并验证 RouterOS 渲染、部署助手、Compose 冒烟及 1/2/3/4/8 源地址实际接收核对
XBOX_CA_BUNDLE=/etc/ssl/cert.pem XBOX_CA_SHA256="$(shasum -a 256 /etc/ssl/cert.pem | awk '{print $1}')" ./build.sh
python3 -B -m unittest discover -v -s tests
node tests/assistant.mjs
sh tests/smoke.sh
sh tests/multiline.sh

# 独立隔离实验机执行 24 小时连续稳定性长测
sh tests/soak.sh 24h
```

Xbox Download Proxy 是独立开源项目，未获 Microsoft、Xbox 或其他游戏平台官方背书。请仅用于有权获取的公开内容。

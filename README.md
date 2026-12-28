# Xbox Download Proxy · Xbox 单线与多线下载代理

面向 Xbox 公共下载域名的显式 HTTP 代理。支持默认出口、指定单个出口，或在 Linux 和 RouterOS 上配置 2 到 8 条线路自动择优。支持请求排队、按需测速、内容分发节点评分和可验证的分段续传。

[可选网页](#可选网页) · [线路配置](#线路配置) · [部署助手](#离线部署助手) · [RouterOS](#routeros) · [工作原理](#代理怎样选择线路) · [故障排查](#常见问题) · [English](README.en.md)

> 实验性项目。默认只开放本机端口。程序不安装根证书、不修改 DNS 或路由、不接管主机或游戏机流量。它不接受 HTTPS CONNECT、授权头、Cookie 和任意站点代理。公开文件的测试结果不能直接推算商店或游戏实速。

## 参考来源与许可

感谢 skydevil88 的 [Xbox下载助手（skydevil88/XboxDownload）](https://github.com/skydevil88/XboxDownload)。下载域名映射参考原项目的[使用说明](https://github.com/skydevil88/XboxDownload#使用说明)，公开测速文件路径取自 [XboxCn1-1 测速条目](https://github.com/skydevil88/XboxDownload/blob/9867f2429e6d916f6370144f10fdb3f43d7929a1/XboxDownload/Models/SpeedTest/SpeedTestDataBuilder.cs#L39-L44)。本项目使用 Go 独立实现多线调度、内容校验与分段续传，未打包原项目程序、源码或服务器地址列表。

本项目以 [MIT + NO CLAUDE 1.0](LICENSE) 许可公开源码。许可对特定主体设有限制，允许其他符合条款的使用者商用。详见[许可模板](https://github.com/the-shop/mitnc/blob/8dea197056e82416279401cd7223d6ff8ad0f198/versions/MITNC-1.0/LICENSE)与[第三方声明](NOTICE)。

## 本机一键启动

需要支持 Compose v2.20.2 及以上版本的 Docker。下载并解压[完整离线安装包](https://github.com/qingforge/xbox-download-proxy/releases/download/v0.2.0/xbox-download-proxy-v0.2.0-kit.zip)，进入 xbox-download-proxy 目录执行以下命令。脚本会根据 Docker 服务器架构选择镜像并校验文件。无需登录 GitHub 或安装 Go。

```sh
./deploy/install.sh --offline
```

在源码目录执行以下命令可拉取固定版本镜像 `ghcr.io/qingforge/xbox-download-proxy:v0.2.0`。

```sh
./deploy/install.sh
```

按环境选择一种方式。源码构建使用 Go 1.23+、curl 和 Docker，第一次构建需要联网获取带校验的 CA 文件。

| 场景 | 命令 |
|---|---|
| GitHub Container Registry 已可拉取 | `./deploy/install.sh` |
| 直接从本机源码构建 | `./deploy/install.sh --build` |
| 从 GitHub Release 下载打包镜像并校验 | `./deploy/install.sh --release` |
| 本地已有 dist 目录中的 tar 和 SHA256SUMS | `./deploy/install.sh --offline` |
| 查看状态 / 停止并移除体验实例 | `docker compose ps` / `docker compose down` |

默认监听 127.0.0.1:18080。已有端口占用时可以先设置 `export XBOX_DOWNLOAD_PROXY_PORT=28080`。默认桥接网络使用 172.29.238.0/29，如与本地网络冲突，需同步修改 compose.yaml 中的子网、网关、监听地址与允许客户端。

### 可选网页

默认关闭。需要实时查看线路时，使用以下命令启动并打开 [本机监测页](http://127.0.0.1:18080/dashboard/)。离线包加上 `--offline`，Linux 主机模式加上 `--host`。

```sh
./deploy/install.sh --dashboard
```

也可设置 `XBOX_DOWNLOAD_PROXY_DASHBOARD=1`。要关闭网页，去掉开关并将变量设为 0，按原模式重新创建容器。网页和只读数据接口 `/dashboard/status` 共用下载端口，仅允许指定客户端直接访问。用实际监听地址和端口替换示例地址。没有独立登录或传输加密，请勿对公网开放。

每两秒采样一次，显示最近一分钟内的客户端速率、累计发送量、各线路测速、在途请求、排队、冷却时间与分段切换次数。数据按发送给客户端的正文统计，不含测速或未交付的重试流量。累计值随容器重启清零。打开页面不会触发测速，暂停刷新不影响下载。页面不展示请求地址或下载记录。

### 验证

只对这个请求指定代理。验证会从公开测速文件下载 1 MiB。

```sh
curl -fsS --noproxy '' -x http://127.0.0.1:18080 \
  -r 0-1048575 -D - -o xbox-download-proxy-sample.bin \
  http://assets1.xboxlive.com/Z/routing/extraextralarge.txt
shasum -a 256 xbox-download-proxy-sample.bin
```

应返回 HTTP 206，首块 SHA-256 为 `97014d2a139d7e3a6dab9a49c2a37215485d3511b699cf9a6735a109b3c0893c`。检查 Xbox-Download-Proxy-Connection、Xbox-Download-Proxy-Server、Xbox-Download-Proxy-Attempts 和 Xbox-Download-Proxy-Queued。响应头只反映向客户端提交响应时的情况，之后的流中迁移不改变已发送的响应头。

### 离线部署助手

打开与镜像同一次构建的 `dist/deploy.html`，或下载对应 Release 的 deploy.html。页面完全在本地运行，提供 Docker、Linux 主机网络、RouterOS SSH 和 WinBox 四种方案。选择出口模式与是否启用网页后，填写示例对应的实际地址，再复制命令或保存脚本。页面不会自动登录、上传或保存配置。WinBox 方案内置同批镜像的 SHA-256、字节数和镜像 ID。

## 线路配置

基础配置为监听地址和一个允许访问的客户端。按源地址列表自动确定线路数量。无需指定运营商，也可使用同一运营商的多条线路。

| 模式 | XBOX_DOWNLOAD_PROXY_SOURCES 示例 | 行为 |
|---|---|---|
| 默认单线 | 留空 | 使用操作系统默认选路 |
| 指定单线 | `172.24.8.3` | 解析和下载均绑定这一个地址 |
| 双线 | `172.24.8.3,172.24.8.4` | 两条线路择优与故障切换 |
| 三至八线 | `172.24.8.3,172.24.8.4,172.24.8.5` | 按需增加源地址，跨线路调度并发请求 |

单线不做跨线测速或切换。显式配置源地址时，需确保地址已绑定，彼此不同，且与监听和客户端地址不同。每条线路的源策略、出站地址转换和隔离规则需事先配置。源地址绑定本身不能保证使用不同宽带，请先逐个核对解析与下载出口。

从 v0.1.0 升级时可沿用原三地址配置。日志和响应头按配置顺序改用 `line-1` 至 `line-8`，默认出口仍为 `direct`。依赖旧运营商名称的统计程序需更新。

| 变量 | 示例 | 用途 |
|---|---|---|
| XBOX_DOWNLOAD_PROXY_LISTEN | 172.24.8.2:18080 | 代理可用的本机 IPv4 和非特权端口 |
| XBOX_DOWNLOAD_PROXY_CLIENT | 192.168.50.17 | 允许的单个客户端 IPv4，按实际 TCP 对端校验 |
| XBOX_DOWNLOAD_PROXY_SOURCES | 172.24.8.3,172.24.8.4,172.24.8.5 | 1 至 8 个不同的本地私网 IPv4，省略时仅使用默认出口 |
| XBOX_DOWNLOAD_PROXY_DASHBOARD | 0 | 设为 1 打开只读监测页 |
| XBOX_DOWNLOAD_PROXY_RESOLVERS | 223.5.5.5,119.29.29.29 | 两个公共 IPv4 解析器，在代理内部使用 |
| XBOX_DOWNLOAD_PROXY_ENCRYPTED_LOOKUP_FALLBACK | 1 | 仅在默认出口没有可选公网地址时使用阿里公共 DNS 的 HTTPS 查询。体验版 Compose 默认开启，设为 0 可关闭，指定源地址后禁用 |

在防火墙上只允许指定客户端访问代理端口，隔离容器与管理网、内网和路由器本机。出站应仅允许必要的解析、HTTP 和回程流量。不要在端口前配置会隐藏客户端真实 IP 的共享 SNAT。

### Linux 单线与多线

使用主机网络，以下示例配置三条线路。若只用默认出口，请清空源地址变量。

```sh
export XBOX_DOWNLOAD_PROXY_LISTEN=172.24.8.2:18080 XBOX_DOWNLOAD_PROXY_CLIENT=192.168.50.17
export XBOX_DOWNLOAD_PROXY_SOURCES=172.24.8.3,172.24.8.4,172.24.8.5
./deploy/install.sh --host
```

可附加 `--offline` 或 `--build`。停止时在同一环境执行 `docker compose -f compose.host.yaml down`。

### RouterOS

需提前安装并启用 [RouterOS Container](https://manual.mikrotik.com/docs/containers/)，使用支持 envlists、memory-high、memory-max、image-id 和 running/stopped 标记的 RouterOS v7。仅覆盖 x86_64 与 arm64。准备一个空闲且隔离的虚拟以太网接口，配置一个监听地址，并为每个指定出口额外配置一个源地址。默认出口只需监听地址。确认网关、防火墙、出站地址转换和选路已就绪。准备已挂载且容量充足的磁盘。安装脚本不变更这些前提，也不会停止旧实例。

**SSH 一键安装**需要 Python 3.10+、OpenSSH、SFTP、已核实的主机指纹和可用的密钥认证。可通过 SSH 别名选择用户和端口。先省略 `--apply` 只做预检。默认从对应 Release 获取 tar 和校验值，本地安装可再加 `--dist dist`。

```sh
python3 deploy/routeros.py --router my-router --disk disk1 --veth veth-xbox-download-proxy \
  --listen 172.24.8.2 --client 192.168.50.17 --sources 172.24.8.3,172.24.8.4,172.24.8.5 --apply
```

省略 `--sources` 时使用默认出口。指定一个或多个地址即可绑定单线或多线。加 `--dashboard` 可启用只读监测页。安装器会校验接口地址集合是否完全匹配。

**WinBox 安装**无需 SSH。打开部署助手，选择 WinBox 和正确架构，核对 tar 文件 SHA-256，上传到对应目录，复制整段命令至终端。检查命令后执行一次，等待导入完成，确认结果带 R 标记。重名、虚拟以太网接口被占用、镜像不符会中止。此方式需要自行确认设备模式、软件包和磁盘状态。

安装会新增二至四个环境变量、一个根目录和一个非特权容器，关闭开机自启，内存软限 128 MiB、硬限 256 MiB。脚本在失败时保留已建资源以供检查。再次运行前核对这些资源的归属。收到 running 后，仍须从允许的客户端验证 206 和真实出口。安装器经过模拟和离线检查，尚未完成空白 RouterOS 实机端到端验收。

**撤回**可在 WinBox 的 Container 列表停止新建的 xbox-download-proxy。确认停稳后仅移除本次新增的实例、xbox-download-proxy-env 和相关文件。使用自定义名称时以实际名称为准。不要删除预先配置的虚拟以太网接口和策略路由。升级时先保留旧镜像和配置，确认空闲后再按维护计划更换，不要同时启动两个共享地址的容器。

## 代理怎样选择线路

- 首次合法请求或排名满 90 秒时，多线模式启动一轮异步测速。每线最多两个 1 MiB 节点样本和三次 2 MiB 线路样本。空闲不周期下载，每轮每条线路最多额外读取约 8 MiB 正文，八条线路合计最多约 64 MiB。
- 每次从本线 DNS 当前返回的公网 IPv4 中选择节点。按线路、域名和 IP 记忆速度两分钟。结合近期吞吐与在途请求数预留线路，失败节点短期降权。多个请求可跨线路分担，一条连接仍受当前路径限制。
- 处理槽 16 个，等待队列 32 个，等待预算 25 秒。已知长度不超过 8 MiB 的响应先缓冲，最多同时缓冲 8 份，失败可整段重试。
- 对大于 8 MiB 的单 Range GET 206，以 1 MiB 为单位统计上游读取时间。慢速迁移最多一次。断流时只补取尚未交付的字节。普通对象要求一致的强 ETag、相同总长、精确的 Content-Range 和无压缩编码。无法确认版本时中止断流响应，由客户端重新请求。
- blocks.json 仅包含公开测试文件 296 个块的 SHA-256，不包含游戏数据。仅对该文件的特定长度与对齐范围使用这些参考值。普通 HTTP 下载没有端到端来源认证，不能用此功能替代厂商签名验证。

## 常见问题

| 现象 | 检查 |
|---|---|
| 403 denied | TCP 对端是否等于 XBOX_DOWNLOAD_PROXY_CLIENT。检查客户端代理设置和源地址转换 |
| 403 host denied / 405 | 请求是否为白名单公共 HTTP 下载，是否使用 GET 或 HEAD |
| 503 busy | 减少并发，按 Retry-After 重试 |
| 503 no usable path | 检查公网 A 记录、Fake-IP、DNS 出口、上游状态与线路冷却。请勿放开私网目的地址过滤 |
| 容器启动后立即退出 | 检查监听与源地址是否实际存在、内存配置和环境变量是否齐全 |
| GitHub Container Registry 无法匿名拉取 | 使用同版本的 Release 或本机源码构建，并核实包可见性 |

## 开发与验证

```sh
go vet ./...
go test -race ./...
VERSION=v0.2.0 ./build.sh
python3 -B -m unittest discover -s tests
python3 -B deploy/kit.py  # 需在 Git 仓库执行，打包 HEAD 和本批镜像
node tests/assistant.mjs
./tests/smoke.sh
./tests/multiline.sh
```

使用双架构本地镜像、Docker Compose 和隔离网络。GitHub Actions 仅在版本标签推送时向 GitHub Container Registry 发布并创建 Release。详见[发布流程](RELEASING.md)。

Xbox Download Proxy 是独立项目，未获 Microsoft 或 Xbox 官方背书。请仅用于有权获取的公开内容。镜像的根证书信任库来自 [curl 的 Mozilla CA 数据](https://curl.se/docs/caextract.html)，使用固定版本和 SHA-256 校验。

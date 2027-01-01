# 全网下载域名优选与 RouterOS 一键安装

下载优选使用 Go 标准库，可独立监听 UDP 与 TCP。服务无需 MosDNS、OpenClash、路由器管理凭据或其他控制器。参考项目为 [skydevil88/XboxDownload](https://github.com/skydevil88/XboxDownload)。

[查看完整域名清单与 RouterOS 命令生成说明](DNS-DOMAINS.md)

[跨域名节点优选与 RouterOS 网页写入](CROSS-POOL-ROUTEROS.md)

## 选择运行模式

登录网页后进入「DNS 优选」，选择模式、出口、域名和检查间隔，保存后立即生效。只读页面不能修改策略。模式变更不会替你修改路由器规则。

| 模式 | 服务行为 | 适用场景 |
|---|---|---|
| 独立 DNS · standalone | 对所选域名的标准 IPv4 地址查询返回优选结果，其他合规查询交给已配置上游 | 内网终端经标准 DNS 端口使用同一解析服务 |
| 条件转发 · conditional | 只接受所选完整域名。无关域名返回 REFUSED，不发送给任何上游。选中域名无候选、暂停优选或查询类型不同则交给独立上游 | 现有 DNS 入口只转发明确选择的下载域名 |
| 仅测速 · benchmark | 关闭 UDP、TCP 解析套接字、自动候选检查和显式下载转发。保留网页、管理接口、健康检查与手动测速 | 初装、离线测试或只比较节点 |

默认未指定监听地址时，独立模式只绑定容器回环动态端口，暂停自动任务。切换到仅测速前请先恢复客户端原解析路径，避免依赖该服务的终端断网。重新启用时若端口被占用，模式保持关闭，网页会报告错误。

全网是指部署允许的内网范围内、实际向本服务发起查询的所有设备。无需逐台授权。客户端使用加密 DNS、其他网关、内置解析或已有缓存时，可能不会经过此服务。DNS 优选不转发游戏文件，不接管现有连接，不能保证游戏实际下载的出口、吞吐或下载中途换线。

## 启动与持久化

| 环境变量 | 示例 | 说明 |
|---|---|---|
| XBOX_DOWNLOAD_PROXY_DNS_MODE | standalone | 新状态目录的初始模式。已保存策略优先 |
| XBOX_DOWNLOAD_PROXY_DNS_LISTEN | 172.24.8.2:1053 | 私网 IPv4 或回环，端口至少 1024。仅回环可用 0 分配动态端口 |
| XBOX_DOWNLOAD_PROXY_DNS_NETWORKS | 192.168.50.0/24,172.24.8.1/32 | 可信私网范围，最多 32 项。条件转发只需允许转发器实际源地址。不能使用公网或全地址范围 |
| XBOX_DOWNLOAD_PROXY_DNS_UPSTREAM | 223.5.5.5,119.29.29.29 | 一或两个独立 IPv4 上游，端口 53。默认沿用部署时的解析器 |
| XBOX_DOWNLOAD_PROXY_STATE | /state/settings.json | 局域网监听必需。状态目录须允许 65534 用户读写 |
| XBOX_DOWNLOAD_PROXY_CLIENT | 192.168.50.17 | 仅限制管理和显式下载客户端，独立于全网 DNS 策略 |

请将服务端口限制在可信内网入口，外部接口保持拒绝。避免让上游通过端口重定向或条件转发回到容器自身。独立模式必须选择能正确处理本地名称的上游，不能把内部域名无意转给公共解析器。不要将容器自身、把相同域名转回容器的网关或 Fake-IP 合成入口用作候选解析器。严格加密上游策略与当前明文转发不兼容。

旧安装的 DNS_CLIENTS 环境变量仅作原来源范围兼容。旧策略缺少 Mode 时自动关闭优选，清空旧候选，管理员检查后重新保存。损坏的策略文件会使解析监听关闭，需核查并重新保存。持久化文件 dns-preference.json 与 settings.json 同目录。更换源绑定后需重新启用优选。回滚旧镜像前恢复对应旧版状态目录。

## 下载节点如何入选

- 默认选择 Xbox 中国一组的 assets1.xboxlive.cn、assets2.xboxlive.cn、d1.xboxlive.cn、d2.xboxlive.cn。网页共提供 17 个完整域名。登录、支付和其他子域名不做通配。带 DNSSEC、复杂扩展选项或非 A 记录的查询不改写。
- 每个域名使用指定线路向配置的上游查询地址。排除私网、虚拟地址及保留地址，优先检查有本线路测速成绩的结果。最多尝试五个地址，保留最多三个 TCP 80 可达节点。默认每 15 分钟重查，允许 2 分钟更新余量。缓存时间最多 30 秒，并受候选剩余有效期约束。
- 默认不自动下载。优先采用测速中心同一域名、同一出口的有效单线复测中位数。没有实测速率时按连接耗时排序。连接耗时不能证明下载速度。默认只发布经过本出口解析和检查的地址。单独开启跨域名优选时，指定地址库的候选还须通过原域名证书和同轮内容对照验证。
- 勾选「每日自动下载复测」后，只有仍有有效速率的合格节点可以发布。后台在空闲时逐域复测，每个候选读取固定公开样本首个 1 MiB，三次内容一致后取中位数。首个基准域名还校验已知摘要。其他样本只核对分段响应和内容一致性，不能证明发行商身份。每个域名每轮最多读取 9 MiB，四个域名最多 36 MiB，全部 17 个最多 153 MiB，不计协议开销。按域名预先记录下一次采样时间，失败或中断可能要等到下一周期。回环隔离不会自动下载。
- 首选在下一次检查时失效，改用健康且符合策略的备选。没有合格结果时回到独立上游，先后尝试两个已配置的服务器，全部失败返回 SERVFAIL。网页分别显示优选、转发、拒绝和失败次数，只保存选中域名的查询事件。
- 仅测速与自动测速分开。地址库每日同步也独立于健康检查，参见[节点更新说明](NODE-SELECTION.md)。

## RouterOS 离线助手

使用离线包中的 dist/deploy.html 选择 RouterOS 的 SSH 或 WinBox 安装，填写已有专用虚拟网卡、监听地址、管理来源、挂载列表、模式、来源网段与上游。安装容器与改变网关 DNS 分开。准备兼容的 Container 软件包、空闲专用接口、隔离防火墙、源选路和独立可写的 /state 挂载列表。安装器不创建共享路由，不更改 DHCP、现网 DNS 或防火墙，不开启自启。

以下均为示例地址。SSH 需要事先核验主机指纹并配置好密钥。管理令牌通过本机环境变量 XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN 提供，至少 16 个字符，建议随机生成并保存在密码管理器。避免使用真实令牌录屏或开启命令跟踪。WinBox 助手提供无网页或只读网页安装。使用 SSH 控制模式安装可写管理台。

```sh
python3 -B deploy/routeros.py --router example-router --disk disk1 \
  --veth veth-xbox-download-proxy --listen 172.24.8.2 --client 192.168.50.17 \
  --dns-mode benchmark --dns-networks 192.168.50.0/24,172.24.8.1/32 \
  --dns-upstream 223.5.5.5,119.29.29.29 --state-mount xbox-state \
  --control --dist dist
```

默认仅通过 SSH 预检。确认目标后附加 `--apply` 才会安装并启动。预检会访问指定主机，离线开发不要执行这个命令。控制台默认在 https://172.24.8.2:18443/dashboard/ ，使用 HTTPS 时明文端口拒绝管理请求。首次登录前通过可信管理通道核对日志中的证书指纹。默认身份文件为 /state/management.pem，包含私钥，不得导出或提交。可通过 MGMT_CERT 和 MGMT_KEY 对应的完整环境变量指定自备证书。

## 网关级自动回退

容器运行中可自行切换候选和上游。容器停机时需要独立入口处理，RouterOS 原生 FWD 不保证自动跳过无响应的目标。[RouterOS DNS 手册](https://manual.mikrotik.com/docs/network-management/dns/)

以下命令仅在本地生成两个待审阅的脚本，不连接路由器。默认四个域名，可用 `--domains` 指定与网页一致的逗号分隔列表。

```sh
python3 -B deploy/dns_guard.py --mode conditional --listen 172.24.8.2 --output review-conditional
python3 -B deploy/dns_guard.py --mode standalone --listen 172.24.8.2 \
  --gateway 192.168.50.1 --interface lan --network 192.168.50.0/24 --output review-standalone
```

- disabled.rsc 的新增规则与计划任务默认全部禁用。两种方案只能选一套，需先在实验路由器验证。rollback.rsc 只移除使用专属标记的计划和规则，执行前仍应核对标记唯一。
- 条件转发要求终端实际使用 RouterOS 自身的解析服务。脚本生成精确 FWD 记录和两条仅作用于路由器发往专用容器地址的 53 到 1053 映射。先单独验证输出链映射，然后才考虑启用计划任务。已被其他目的地址转换规则截走的客户端查询不会自动进入 FWD。域名清单或模式修改后必须同步核对外部规则。
- 独立模式仅为指定网段访问指定网关地址的 UDP/TCP 53 生成两条规则，要求容器网段与客户端网段分离。先确认现有基础解析可独立工作，检查规则位置与冲突，安装助手不会代替管理员更改顺序。
- 计划任务每 30 秒用清单首域名向容器端口发起 IPv4 查询。探测成功时启用对应交接规则，失败时禁用，后续新查询回归原路径。需允许网关在容器网段的实际源地址。单域名探测不能覆盖所有域名、协议或错误内容，切换受探测时间、缓存和连接跟踪影响，无法保证零中断。网关自身停机也不在保护范围内。[RouterOS 脚本手册](https://manual.mikrotik.com/docs/developer-guides/scripting/)
- 还未在真实 RouterOS 验证脚本、计划任务权限、规则顺序、故障收敛及恢复，勿直接导入生产网关。

## 开发验证

```sh
GOPROXY=off go test -race ./...
node tests/dashboard_ui.mjs
python3 -B -m unittest discover -s tests -p 'test_dns_deployment.py'
# 本地构建两个镜像后执行
node tests/assistant.mjs
python3 -B tests/dns_images.py
```

浏览器脚本 tests/dashboard_browser.mjs 依赖本机 playwright-core 与 Chromium，使用临时令牌、合成地址库和回环端口。镜像测试使用本机 Docker，禁用镜像拉取和外部网络，完成后移除测试容器。离线包解压后可用 `python3 -B deploy/verify_offline.py` 比对源码、二进制和容器内容。

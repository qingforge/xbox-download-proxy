> 本次三种运行模式的验证范围见 [v1.2.0-rc.1 本地隔离验收](DNS-VALIDATION.md)。

> **历史记录**　以下内容保留原移植阶段的设计与验证记录。第九候选版已移除文件回传、商店搜索比价、设备和磁盘工具。当前范围见[节点优选](NODE-SELECTION.md)和[部署手册](DEPLOYMENT.md)。

# Xbox Download Proxy 自动化测试、浏览器、双架构容器与长稳验证报告

当前候选版见第三候选版验证说明。下文保留早期测试环境和历史数据。

本文档记录 `v1.0.0-rc.1` 候选版完成全部 P0-01～P0-06、P1-01～P1-06 修复与 77 项功能补齐后的真实离线自动化测试、真实无头 Chromium 浏览器、双架构 Docker 容器（`linux/amd64` 与 `linux/arm64`）、1/2/3/4/8 源地址实际接收核对、8/16 并发 `32 MiB` 流式故障压测及长稳浸泡实测数据。

> **验证边界与诚实性声明**：
> - 全程在本地隔离环境执行，**零外网 CDN 流量消耗，未连接或修改生产环境任何真实 RouterOS 设备，未接管现网 DNS 或 Xbox 流量，未对外发布或推送**。
> - 报告中的本地模拟与进程内流式吞吐量仅反映软件代理与校验路径的无阻塞处理能力，**严禁等同于成都现场真实多宽带下载速度**。
> - **24 小时隔离长测状态**：已执行 `120s`（`1,321,625` 次请求）与连续计时 `300s`（`2026-12-29T07:08:26Z` 至 `2026-12-29T07:13:26Z`，`3,258,272` 次请求）两轮高密度故障注入浸泡验证；**完整 24 小时墙钟时长隔离长测（`sh tests/soak.sh 24h`）尚未在本次会话内跑满真实 24 小时，按严格验收标准如实记为“未完成（待专用隔离容器/虚拟机跑满 24 小时墙钟时间后再申请成都隔离复测）”**。

---

## 一、环境信息与双架构离线构建产物校验摘要

| 项目 | 实测值 |
| --- | --- |
| 权威版本源 (`VERSION`) | `v1.0.0-rc.1` |
| 构建与测试环境 | macOS `darwin/arm64` · Go `go1.27.0 darwin/arm64` · Docker Desktop (`linux/arm64` + `linux/amd64`) · Headless Chromium (Playwright) · Node.js `v22.18.0` · Python `3.13` |
| 离线构建参数 | `CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=off -trimpath -ldflags="-s -w"` + 强制 `dist/cacert.pem` SHA-256 校验 |
| `xbox-download-proxy-amd64` | SHA-256: `a4308b0a4f145076c9ceb9bafd25c53a0011cab1c403beb62b54f3ade8cd32b4` |
| `xbox-download-proxy-arm64` | SHA-256: `5331db9f0171d6a308c7aa4894b56a1a2887b94eeb138c03a2a2ad1bf642a3d2` |
| `xbox-download-proxy-ext-amd64` | SHA-256: `bd4df47dd452ef4f7f1ef3369625b98aa4b92ba56b6a2f5a902a20cef9f93015` |
| `xbox-download-proxy-ext-arm64` | SHA-256: `2e8fbbd48552d851ad621089ef46cf600b39baa23d637ebdf6091e9fc866f80f` |
| `xbox-download-proxy-helper-amd64` | SHA-256: `02148f20358d7fd5bff2ff25c1ab5f8a423fb8569152a35476e06a31a309e15a` |
| `xbox-download-proxy-helper-arm64` | SHA-256: `d31303bdbb97256bcebcd9d39b86bf5b2f31088c22f4b7a4260d61dee96b5a85` |
| `xbox-download-proxy-v1.0.0-rc.1-amd64.tar` | SHA-256: `08f439b0a002e0a3aeaf03da663a6a8783c46aa2487700cb1ed6e0700d631e65` |
| `xbox-download-proxy-v1.0.0-rc.1-arm64.tar` | SHA-256: `f873490f789bce96e075c86ffdce6db2f0861270f62045da4712fa10b30b5018` |

---

## 二、P0 与 P1 全部 12 项缺陷根因、修复与回归验证表

| 编号 | 根因分析 | 修改文件 | 回归用例 | 修复后实测断言结果 | 残余风险 |
| --- | --- | --- | --- | --- | --- |
| **P0-01** | `ServeHTTP` 先把国际站映射为 `.cn` 再按目标平台查策略，导致国际站 `direct`/禁用/首选 `line-2` 失效且 `StrictLine`/`LinePriorities` 未接入选路 | `platforms.go`, `main.go`, `dispatch.go`, `repair.go`, `monitoring.go` | `TestReviewPlatform` | 国际站 `direct` + 国内禁用严格按原域名直连（`0` 代理字节）；`StrictLine` 贯穿首连、重试与流中续传；`/api/v1/platforms/simulate` 与转发共用 `resolvePlatformDecision` | 无已知功能缺陷 |
| **P0-02** | 写入未校验读取上限 `64 KiB`（500 条规则 `77 KiB` 重启报废）；`saveWithBackup` 无条件把已损坏主文件拷入 `.prev`；同条数改地址差异为空 | `store.go`, `settings.go` | `TestReviewStore`, `TestReviewLargeImport` | 读写统一 `decodeSettingsBytes`（`512 KiB`），500 条规则落盘与冷启动重读 100% 成功；仅从校验合法原文件轮转 `.prev`；按规范键逐条输出差异 | 超 512 KiB 极端配置按设计显式拒绝 |
| **P0-03** | DNS 先停旧监听再绑新端口（冲突导致旧监听丢失仍返 200）；容器重启未调 `dnsSvc.configure`；`SRV` 误返 `rcode=0`；`passthrough` 仍走空答；`strict` 被单域 `upstream` 绕过；`Log=false` 仍记 4 笔日志 | `dns_service.go`, `doh_ext.go`, `route.go`, `main.go` | `TestDNSTransactionalPortConflictStartupRecoveryAndWireRCODEs`, `browser_e2e_verify.py`, `container_e2e_verify.sh` | 端口冲突返 `409` 且旧监听继续应答；`arm64`/`amd64` 容器重启与重挂卷 100% 恢复 DNS 监听并通过 `-check`；`SRV` 返 `NOTIMP(4)`；`AAAA` 真实透传；`strict` 零明文泄露；双日志关闭记 `0` 条 | 默认关闭 DNS 监听，禁止未授权绑 53 端口 |
| **P0-04** | 本地回传退化为按文件名猜测，忽略 `If-Match`/`If-Range` 与复制错误且绕过并发门控 | `downloads.go`, `main.go` | `TestReviewLocal` | 仅按精确相对路径或唯一 `(ContentID, Version)` 匹配并纳入 `s.slots` 门控；不匹配 `If-Match` 返 `412`（`0` 字节），支持中途换件检测与 I/O 错误记账 | 建议大包目录只读挂载外部 NAS |
| **P0-05** | 多脚本硬编码旧版本号；`build.sh binaries` 跳过 CA 校验；`kit.py` 用 `git archive HEAD` 混入旧源码与新二进制 | `VERSION`, `build.sh`, `deploy/kit.py`, `deploy/install.sh`, `deploy/routeros.py`, `deploy/render.py` | `tests/test_packaging.py`, `container_e2e_verify.sh` | 单一 `VERSION` 源；缺失/篡改 CA 包立即失败；`kit.py` 默认拒打脏工作树，`--snapshot-dev` 打包工作树全部文件 SHA-256 精确一致；`--rollback` 故障演练通过 | 正式发版仍须在干净 Git 标签执行 |
| **P0-06** | `control` 无令牌时对客户端开放全部写权限；网页可改 `ExtensionURL` 形成 SSRF；无独立管理 TLS 轮换与令牌吊销 | `security_tls.go`, `monitoring.go`, `ext_bridge.go`, `main.go` | `TestRBACRoles`, `TestManagementTLSAuthRevocationMirrorAndDeviceBridge`, `browser_e2e_verify.py` | 零令牌下管理写请求全部 `403`；网页改写 `ExtensionURL` 返 `400`；独立 TLS 1.2+ 管理监听、证书热轮换与令牌/设备即时吊销生效 | 生产环境必须配置高熵管理令牌 |
| **P1-01** | 无校验探测可篡改正式节点评分；上一测速协程退出可误清空新测速任务的 `probeCancel` | `nodes.go`, `monitoring.go` | `TestPerDomainResolverRulesComparisonAndBatchNodeProbes` | 严格分离 SHA-256 验证分与 `diagnosticOnly` 诊断分；取消句柄绑定唯一 `jobID` 且重复提交幂等去重 | 无 |
| **P1-02** | `304`/`412`/`416` 均被记为 `503 failed`；流中切换次数取全局差值造成并发串扰；缺少五桶独立流量与接口计数状态 | `main.go`, `downloads.go`, `dashboard.go` | `TestReviewTasks`, `TestStreaming8And16Workers32MiBWithFaults` | `304`/`412`/`416` 原样入账；每请求 `atomic.Int64` 独立计切换次数；交付/重试/测速/回传/网关接口（`unavailable`）五桶独立对账 | RouterOS 物理口总流量由路由器自身采集 |
| **P1-03** | 浏览器 `GET /api/v1/ext/rules` 因缺自定义头返 `403`；扩展规则未接入核心选路；`VerifyMirrorIdentity` 未接入数据面 | `ext_bridge.go`, `main.go`, `settings.go`, `monitoring.go` | `TestExtensionServiceFullHTTPProtocolAndOptInSharing`, `TestManagementTLSAuthRevocationMirrorAndDeviceBridge`, `browser_e2e_verify.py` | 浏览器 `GET /api/v1/ext/rules` 返 `200`（写操作仍验权）；规则包原子发布至核心 `ExtRules`；镜像接入下载链路且强 `ETag`/跨域重定向违规即刻中止 | 无 |
| **P1-04** | 同名商品跨 `ProductID` 串包；远程包头未拒非零偏移且前后端截断阈值不一致（64B vs 32B）；改名非原子；签名链接伪造跨域变体 | `internal/extsvc/store.go`, `internal/extsvc/packages.go`, `dashboard.html` | `TestReviewAssociation`, `TestPackageHeaderInspectIndexAndSafeRename`, `TestVariantLinksAndProductIDExtraction` | `9PRODUCT0001` 绝不混入 `9PRODUCT0002`（缺 ID 仅列候选）；统一 `64B` 阈值并拒非零 `Content-Range`；`os.Link` 原子不覆盖改名；签名链接仅保留原域 | 无 |
| **P1-05** | 英文系统设置页残留 `208` 个汉字；部分交互与窄屏/失效会话恢复未闭环 | `dashboard.html` | `tests/dashboard_ui.mjs`, `browser_e2e_verify.py` | 517 词条简/繁/英字典全覆盖；真 Chromium 切换 `en-US` 后可见系统页汉字数为 **`0`**（`208 -> 0`），`390x844` 视口 `[390, 390]` 无溢出，`401` 会话恢复正常 | 用户自定义线路标签保留用户原文 |
| **P1-06** | `-race -shuffle=1798513108961262000` 下 `TestAsync` 因累积未回收堆触发高压跳过及跨用例后台扫描竞态失败 | `dispatch.go`, `queue.go`, `dispatch_test.go`, `main_test.go` | `TestAsync`, `TestRefreshMemoryPressureSkipAndRecover`, `scripts/verify-all.sh` | 水位附近主动核实真实驻留堆 + 可控时钟/内存依赖注入 + 用例间排空后台协程；默认/`86MiB`/`128MiB` 共 12 轮乱序 `-race` **100% 通过** | 无 |

---

## 三、全包语句覆盖率与关键协议函数覆盖对比

执行命令：`XBOX_VERIFY_SOAK=120s sh scripts/verify-all.sh`

| Go 包路径 | 语句覆盖率 | 说明 |
| --- | ---: | --- |
| `github.com/qingforge/xbox-download-proxy` | `70.1%` | 核心调度、DNS、平台规则、TLS 安全、本地回传与管理 API |
| `github.com/qingforge/xbox-download-proxy/internal/extsvc` | `75.7%` | 微软商店、42 市场比价、汇率刷新、包头识别、节点分享与规则回滚 |
| `github.com/qingforge/xbox-download-proxy/internal/pchost` | `60.1%` | 可选电脑助手（网卡看门狗、`hosts` 冲突保护、注册表备份、虚拟盘双步 PIN） |
| `github.com/qingforge/xbox-download-proxy/cmd/xbox-proxy-helper` | `62.5%` | 电脑助手 HTTP 服务引导与 Bearer 鉴权 |
| `github.com/qingforge/xbox-download-proxy/cmd/xbox-proxy-ext` | `21.1%` | 扩展服务 CLI 参数与域名白名单辅助函数 |
| `github.com/qingforge/xbox-download-proxy/selector` | `100.0%` | 纯函数评分与 5 分钟防抖选路算法 |
| **全仓总计 (`total:`)** | **`70.4%`** | **较审查基线 `66.3%` 提升 `+4.1` 个百分点** |

原审查报告指出的零覆盖协议盲区现已全部由本地真实协议测试覆盖：
- `measure` (`route.go:423`)：`0.0%` → **`83.3%`**
- `fetch` (`route.go:163`)：`0.0%` → **`72.7%`**
- `bench` (`route.go:386`)：`0.0%` → **`59.3%`**
- `Search` (`internal/extsvc/store.go:296`)：`0.0%` → **`82.8%`**
- `fetchDisplayCatalogProduct` (`internal/extsvc/store.go:662`)：`0.0%` → **`95.3%`**
- `RefreshCollectionFromEndpoint` (`internal/extsvc/store.go:449`)：`0.0%` → **`66.7%`**
- `RefreshFromEndpoint` (`internal/extsvc/markets.go:125`)：`0.0%` → **`72.2%`**

---

## 四、真实无头 Chromium 浏览器与本地 DNS 套接字端到端实测

执行验证：真实 Playwright Headless Chromium 连接本地临时核心与扩展进程（网络拦截器强制阻断一切非 `127.0.0.1` 请求）：

1. **失败关闭控制模式**：未配置任何令牌启动 `XBOX_DOWNLOAD_PROXY_DASHBOARD=control`，`GET /dashboard/status` 返回 `200`，`POST /api/v1/config/apply` 返回 **`403`**。
2. **拓扑 A（无扩展 `no-ext`）+ RBAC 权限矩阵**：`extensionService.online=false`；配置修改在未登录 / `viewer` / `operator` / `admin` 下分别返回 **`401 / 403 / 403 / 200`**；`operator` 刷新 DNS 缓存返回 `200`（`viewer` 返回 `403`）；真实 HTTP `Range: bytes=0-63` 下载返回 **`206`** 且字节完全一致。
3. **拓扑 B（内嵌扩展 `embedded-ext`）全量 18 主视图 + 10 子页遍历**：
   - 遍历全部 18 个主导航页面及 `store` 5 个子页、`dns` 5 个子页：**JS `pageerror = 0`**，**非 `2xx` HTTP 响应 = `0`**（`GET /api/v1/ext/rules` 返回 **`200`**，修复前为 `403`）。
   - 页面点击暂停新下载后真实下载返回 `503`，点击恢复后返回 `206`；系统设置修改 `Parallel=4` 差异预览卡片可见并保存生效。
   - 切换 `zh-Hant` → `en-US` + `dark` 深色主题：可见 `[data-pane="system"]` 页面文本汉字计数 = **`0`**（修复前为 `208`），在英文界面保存 `Parallel=6` 后业务策略保持不变。
   - 移动端视口 `390x844`：`[scrollWidth, innerWidth] = [390, 390]`，零横向溢出；模拟失效令牌触发 `401` 后更新令牌即刻恢复正常。
4. **本地实时 UDP/TCP DNS 套接字与端口占用保活**：
   - UDP `A` 与 TCP `A` 均返回 `rcode=0, answers=1 (192.0.2.7)`；UDP `AAAA`（`filter_unmatched`）返回 `rcode=0, answers=0`；UDP `SRV`（`qtype=33`）返回 **`rcode=4` (`NOTIMP`)**（修复前误返 `0`）。
   - `Log=false` 且 `DNSQueryLog=false` 时：新增解析记录数 = **`0`**（修复前为 `4`）。
   - 预占端口后提交 `DNSListen` 变更：返回 **`409`**，`ConfigVersion` 不变，原 DNS 监听端口保持绑定并继续正常应答 UDP 查询。
5. **拓扑 C（独立远程扩展 `remote-ext`）与拓扑 D（扩展进程掉线 `offline-ext`）**：
   - 远程扩展在线时加载全部 `42` 个市场（`200`），网页尝试篡改 `ExtensionURL` 被拒绝（**`400`**）；终止远程扩展进程后，浏览器访问商店页零 JS 异常并友好提示离线，核心 `206` 分段下载完全不受影响。

---

## 五、双架构 Docker 容器、1/2/3/4/8 源地址实际接收核对与回退演练

1. **双架构（`linux/arm64` 与 `linux/amd64`）最小权限、重启恢复与重挂卷验证**：
   - 容器实测属性：`User=65534:65534`、`ReadonlyRootfs=true`、`NetworkMode=none`、`Memory=268435456` (`256 MiB`)、`cap-drop ALL`、`no-new-privileges`。
   - 两个架构均执行保存 `Parallel=6, DNSEnabled=true, DNSListen=127.0.0.1:19539` → **`docker restart` 同容器重启** → **销毁容器并新建容器重挂同一 `/state` 卷**：
     - `arm64`：`restart` 与 `remount` 后 `parallel=6 savedEnabled=true bound="127.0.0.1:19539" tcpListening=true udpAnswer=192.0.2.99`，`/xbox-download-proxy -check` 退出码 `0`（修复前重启后 `bound="" tcpListening=false`）。
     - `amd64`：`restart` 与 `remount` 后 `parallel=6 savedEnabled=true bound="127.0.0.1:19539" tcpListening=true udpAnswer=192.0.2.99`，`/xbox-download-proxy -check` 退出码 `0`。
2. **1、2、3、4、8 源地址绑定出口实际接收核对（`sh tests/multiline.sh`）**：
   - 在无 NAT 隔离 Docker 桥接网络上，分别部署 `n = 1, 2, 3, 4, 8` 个源地址（`172.30.249.10` 至 `172.30.249.66`）的非特权只读代理容器，并由各独立模拟上游（`192.88.99.1` 至 `192.88.99.8`）记录收到的内核真实 TCP `RemoteAddr` 源地址：
   - 全部 `1 + 2 + 3 + 4 + 8 = 18` 条次跨桥接 HTTP `206`（`131,072 B`）下载请求中，上游实测接收源 IP 与 `line-1..line-8` 绑定源 IP **18/18 100% 精确吻合，零串线**。
3. **打包防护、端口冲突与故障升级回退演练**：
   - `python3 -B -m unittest discover -v -s tests`（14 项测试）与 `node tests/assistant.mjs` 全部通过。
   - `python3 -B deploy/kit.py` 默认拒绝脏工作树；`--snapshot-dev` 生成的开发快照包全部抽样源码 SHA-256 与当前工作树完全一致。
   - 宿主机端口被占用时 `./deploy/install.sh --offline` 安全拒绝启动，不覆盖在用端口。
   - 模拟注入损坏升级镜像触发健康检查失败后，执行 `./deploy/install.sh --control --rollback dist/xbox-download-proxy-v1.0.0-rc.1-arm64.tar` 在 `2.6s` 内恢复 `Healthy` 状态，且持久化配置 `Parallel=5` 完整保留。
   - 验证结束后全部临时测试容器、网络、数据卷与临时测试标签已清理完毕。

---

## 六、8 / 16 并发 × `32 MiB` 大文件流式故障测试与长稳浸泡实测

### 6.1 `GOMEMLIMIT=128MiB` 下 8 与 16 并发 × `32 MiB` 合成大文件流式故障压测

执行命令：`GOTOOLCHAIN=local GOPROXY=off GOMEMLIMIT=128MiB go test -v -count=1 -run '^TestStreaming8And16Workers32MiBWithFaults$' .`
（同时覆盖：单节点流中断流、整线故障冷却、慢连接切线、错误版本 `ETag` 拒绝、运行中配置热更新、远程扩展服务全程离线，且禁止整包内存缓存）

| 并发工作线程 | 流式总数据量 | 完整 SHA-256 校验 | 各线路实际交付分布 | P95 排队等待 | 流中无损切换 / 注入断流 / 错版拦截 | 峰值 `HeapAlloc` / `HeapInuse` / `Sys` | 结束后 `HeapAlloc` / 协程数 |
| ---: | ---: | :---: | --- | ---: | :---: | ---: | ---: |
| **8 并发**（每线程 `32 MiB`） | `256.0 MiB` | **`8 / 8` 通过**（零错包） | `line-1: 160.0 MiB`, `line-2: 32.0 MiB`, `line-3: 64.0 MiB` | `0 ms` | `2 / 2 / 2` | `8.60 MiB` / `10.09 MiB` / `21.97 MiB` | `4.59 MiB` / `4` |
| **16 并发**（每线程 `32 MiB`，`Parallel=8` 排队门控） | `512.0 MiB` | **`16 / 16` 通过**（零错包） | `line-1: 320.0 MiB`, `line-2: 32.0 MiB`, `line-3: 160.0 MiB` | `19 ms` | `5 / 5 / 5` | `13.09 MiB` / `14.36 MiB` / `26.00 MiB` | `8.84 MiB` / `5` |

> 实测结论：`16` 并发 × `32 MiB` 流式下载在 `128 MiB` 内存软上限与 `256 MiB` 容器上限内内存余量充裕（峰值 `Sys` 仅 `26.00 MiB`），零错包、零错线、零 OOM、零协程泄漏，安全支持 `16` 并发满载运行。

### 6.2 连续故障注入隔离浸泡测试（`120s` 与 `300s` 真实计时记录）

| 浸泡批次 | 真实 UTC 起止时间 | 持续时长 | 成功请求数（失败数） | 注入上游故障次数 | 累计交付数据量 | 起始堆 → 结束堆（净变化） | 运行时 `Sys` / 收敛协程数 |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `verify-all.sh` 回归批次 | `2026-12-29T06:35:09Z` – `06:37:09Z` | `120s` (`2m0s`) | `1,321,625` (`0`) | `82,601` | `165,203.12 MiB` (`161.33 GiB`) | `362 KiB` → `561 KiB` (`+0.20 MiB`) | `21.27 MiB` / `2` |
| 扩展连续浸泡批次 | `2026-12-29T07:08:26Z` – `07:13:26Z` | `300s` (`5m0s`) | `3,258,272` (`0`) | `203,641` | `407,284.00 MiB` (`397.74 GiB`) | `460 KiB` → `717 KiB` (`+0.25 MiB`) | `22.55 MiB` / `2` |
| **24 小时满周期隔离长测** | **未完成（待专用隔离机执行）** | 目标 `24h` | — | — | — | — | 执行命令：`sh tests/soak.sh 24h` |

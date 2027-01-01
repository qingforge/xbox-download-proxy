# Xbox Download Proxy 技术架构设计

## 1. 设计原则与安全边界

Xbox Download Proxy 是一套面向 RouterOS v7 与 Linux 容器环境的轻量级、支持单线及多线（1～8 线）自动择优、支持 13 个游戏平台规则管理、完全通过内嵌离线网页管理的模块化下载加速系统。

核心架构严格遵循以下工程与安全约束：
1. **核心独立运行**：核心 Go 服务（`xbox-download-proxy`）零第三方外部 Go 模块依赖，不依赖外部数据库、电脑或云端控制服务；网页关闭、扩展服务未部署/离线时，核心单线与多线下载调度、域名解析、流中分段补偿与故障恢复 100% 正常运作。
2. 核心服务使用非特权容器。定时更新脚本单独运行，地址更新与测速、结果应用相互独立。详见[域名和地址分组](NODE-SELECTION.md)。
3. **默认失败关闭（Fail-Closed）与防 SSRF 锁定**：网页控制模式（`XBOX_DOWNLOAD_PROXY_DASHBOARD=control`）未配置管理令牌时拒绝一切管理写操作（`403`）；远程扩展服务地址仅由部署环境变量 `XBOX_DOWNLOAD_PROXY_EXT_URL` 锁定，禁止通过网页配置改写为任意内网/外网端点；吊销令牌即时阻断旧会话（`401`/`403`）。
4. **严格非开放代理边界**：仅代理获准公开游戏下载域名，拒绝 `CONNECT` 隧道、凭据转发（`Authorization` / `Cookie` / `Proxy-Authorization`）及私网/环回上游拨号，绝不代签第三方 TLS 站点或向客户端植入根证书。
5. **内容完整性优先**：所有请求内换节点重试、授权镜像切换与 `> 8 MiB` 流中分段补偿均强制校验对象一致性（内置 296 块 SHA-256 清单，或一致的强 `ETag` + `Content-Range` 总长与偏移 + `identity` 编码）。

---

## 2. 运行组件

```
管理员浏览器（内嵌离线 Web 管理平台 dashboard.html · 零外部 CDN）
  │  (支持同端口受控访问，或独立 TLS 1.2+ 管理入口 XBOX_DOWNLOAD_PROXY_MGMT_LISTEN)
  ▼
[1. 核心服务 (xbox-download-proxy · RouterOS / Linux 非特权容器 · 内存上限 256 MiB)]
  ├── configstore : 独立事务化配置仓库（512 KiB / >=500 规则）、ConfigVersion、PolicyEpoch、干净 .prev 备份、按规则键差异预览与回滚
  ├── security    : 失败关闭三级 RBAC（viewer / operator / admin）、独立 TLS 证书热轮换与 30 天预警、令牌即时吊销、全量递归脱敏审计
  ├── resolver    : 逐线与按域 DNS/DoH 解析（strict 模式零明文泄露）、事务化预绑定 UDP/TCP 测试沙盒、重启自动恢复、标准 RFC 1035 RCODE 与 IPv6 透传
  ├── platform    : 13 平台版本化内置目录、映射前统一策略判定（proxy/direct/redirect/observe/deny + StrictLine）、线上策略命中模拟器、静态导出
  ├── scheduler   : 1～8 线动态负载调度、可调度验证分与诊断分严格分离、请求内同线多节点重试、四级故障隔离与半开单请求恢复
  ├── transfer    : FIFO 门控队列、三级按需缓冲池（<=256KiB / 1MiB / 8MiB + 内存水位主动回收）、强身份流式分段补偿与授权镜像校验
  ├── selection   逐域名分批测试、出口对比、一次性应用与命中验证
  ├── ext_bridge  : /api/v1/ext/* 受控桥接（区分浏览器只读 GET 200 与管理写权限、支持未配对离线回退、内嵌或部署锁定远程扩展）
  │
  ├──(可选部署锁定 HTTP Bearer 通道 XBOX_DOWNLOAD_PROXY_EXT_URL / 或 XBOX_DOWNLOAD_PROXY_EXT_EMBED=1)
  │     ▼
  │   [2. 可选扩展服务 (xbox-download-proxy-ext · NAS / 独立 Linux 服务器)]
  │     ├── sharing  : 默认永久关闭的独立授权优选节点分享（>=20 MiB/s 门槛、48h 去重、零游戏 URL 白名单、一键撤销）
  │     └── rules/up : SHA-256 扩展规则包校验/差异预览/原子发布至核心/回滚、按保留期历史统计、受控升级与回退计划
```

---

## 3. 事务化配置仓库与策略代号隔离（ConfigStore & PolicyEpoch）

1. **配置与网页彻底解耦**：`server`、`router` 与 `dnsSvc` 直接消费 `*configStore` 快照，在 `XBOX_DOWNLOAD_PROXY_DASHBOARD=0/1/control` 下保持完全一致的数据面策略与启动恢复行为。
2. **写入/读取统一解码限额与干净 `.prev` 轮转**：保存前先通过与冷启动完全一致的 `decodeSettingsBytes`（`512 KiB` 上限，支持 `>= 500` 条自定义 DNS 规则）做往返解码校验；仅当原磁盘主文件通过完整解码校验时才将其复制至 `.prev`，防止主文件损坏自愈后的下一次保存覆盖干净备份。
3. **双层版本与跨组件事务提交**：
   - 修改 `DNSEnabled` / `DNSListen` 时，先在内存外预绑定新 UDP+TCP 端口（`prepareListener`），再写入 `ConfigStore`，最后原子切换监听（`commitPreparedListener`）；端口被占用时返回 `409 Conflict`，原监听与 `ConfigVersion` 毫发无损。
   - 异步测速、节点探测与 DNS 缓存全部绑定 `PolicyEpoch`，过期任务结果一律丢弃并记录 `StaleDrops`。

---

## 4. 平台动作先行、统一调度与四级故障隔离

1. **原始域名策略先行（`resolvePlatformDecision`）**：收到请求或执行 `/api/v1/platforms/simulate` 时，先对原始 `Host` 判定所属平台启用状态、动作（`proxy` / `direct` / `redirect` / `observe` / `deny`）、`PreferredLine` 与 `StrictLine`，随后仅在原平台与目标 `xbox-cn` 均允许且无条件头/签名参数时执行 `.com -> .cn` 换源。
2. **验证分与诊断分隔离**：仅通过 296 块 SHA-256 基准校验（或实际验证传输）的样本写入可调度评分；手工导入与非基准探测结果标记为 `diagnosticOnly`，不篡改正式调度顺序。
3. **四级故障域隔离**：分别维护节点级 `(Epoch, WAN, Host, IP)`、域名级 `(Epoch, WAN, Host)`、解析器级 `(Epoch, WAN, Resolver)` 与整线级 `(Epoch, WAN)` 状态；上游 `304`/`403`/`404`/`412`/`416` 与客户端主动断连不扣减健康分，每个请求独立记录自身状态码、有效字节与流中切换次数。

---

## 5. 内存预算与压力保护机制

| 指标 | 设计目标 | 实测表现与保护机制 |
| --- | --- | --- |
| 容器硬上限 (`memory-max`) | `256 MiB` | RouterOS / Docker `256 MiB` 限制 + `GOMEMLIMIT` 软限制 + TCP 读写缓冲上限 |
| 空闲与浸泡后堆内存 | `<= 32 MiB` | 空闲堆 `0.31 MiB`；120s 浸泡（`1,321,625` 次请求）后堆仅 `561 KiB`（`Sys 21.27 MiB`） |
| 16 并发 × 32 MiB 流式峰值 | 零整包缓存 | 累计流式传输 `512 MiB` 期间峰值 `HeapAlloc 13.09 MiB`、`Sys 26.00 MiB`，16/16 SHA-256 完整匹配 |
| 水位保护与主动回收 | `160 / 192 MiB` | 接近水位且累计分配增长时先触发垃圾回收核实真实驻留量；高压下自动清空缓冲池并跳过主动测速，压力解除后自动恢复 |

# Xbox Download Proxy 开发维护指南

## 1. 许可、范围与合规红线

- **许可证**：[MIT + NO CLAUDE 1.0](../LICENSE)（`SPDX-License-Identifier: LicenseRef-MITNC-1.0`）。开发、测试、文档编写及代码审查严格遵守 `LICENSE` 第二节条款。
- **独立实现与致谢**：参考 [skydevil88/XboxDownload v3.0.3](https://github.com/skydevil88/XboxDownload/tree/b7d140782705f39cfbc06732916933298bc70e35) 公开功能设计与协议行为，采用 Go 标准库与内嵌离线 Web 前端完全独立编写，保留 [NOTICE](../NOTICE) 致谢说明。
- **运行组件**：
  1. **核心服务 (`xbox-download-proxy`)**：非特权只读容器下载代理、多线调度、事务化配置与 DNS 沙盒、内嵌三语管理台。
  2. 内嵌网页管理平台支持分组筛选、全量任务、配置和监测。
  3. 可选扩展服务提供规则和统计、节点分享及升级计划。
- **现网与仓库红线**：
  - 保留历史基线证据（`docs/architecture/baseline-result.txt`、`baseline_test.go.txt`）与工作树全部成果。
  - 严禁连接或修改生产环境等真实 RouterOS 设备，严禁接管现网 DNS 或游戏流量。
  - 未经明确确认，禁止执行 `git push`、创建正式 Release 或推送容器镜像。

---

## 2. 本地开发环境要求

- **Go 工具链**：Go 1.23+（日常全程支持 `GOTOOLCHAIN=local GOPROXY=off` 纯离线零外网编译与测试）。
- **辅助工具**：POSIX `sh`、Node.js 18+（离线 DOM 与部署助手校验）、Python 3.10+（打包/CA 校验/RouterOS 模拟测试，可选 Playwright Chromium 执行真浏览器端到端验收）、Docker（支持 BuildKit 离线构建 `linux/amd64` 与 `linux/arm64`）。

---

## 3. 代码结构与模块职责

| 文件 / 目录 | 模块职责 |
| --- | --- |
| `VERSION` | 全仓唯一权威版本源（供 `build.sh`、`deploy/kit.py`、`deploy/render.py`、`deploy/routeros.py`、`deploy/install.sh` 共用） |
| `main.go` / `config.go` | HTTP 入口、客户端与桥接自检 `/healthz` ACL、映射前平台策略门禁、三级缓冲、同线换节点/跨线转发、授权镜像切换、状态启动恢复 |
| `store.go` / `settings.go` | 事务化 `ConfigStore`（`512 KiB` / `>=500` 规则）、干净 `.prev` 轮转、按规范规则键逐条差异计算、`PolicyEpoch` 隔离与不可变审计 |
| `security_tls.go` | 失败关闭 RBAC 判定、独立 TLS 1.2+ 管理监听器、证书自动生成/热轮换/30 天到期预警、管理令牌即时吊销表 |
| `route.go` / `doh_ext.go` | 逐线源绑定 HTTP/DoH 拨号、`DoHMode=strict` 零明文保护、IPv6 上游 DoH 查询、296 块 SHA-256 基准探测 |
| `dispatch.go` / `nodes.go` | 1～8 线动态调度、`LinePriorities` 与 `StrictLine`、可调度验证分与诊断分分离、四级故障隔离与半开恢复、`jobID` 绑定测速取消 |
| `dns_service.go` | 事务化 UDP+TCP 端口预绑定与原子切换、RFC 1035 RCODE（`NOERROR`/`SERVFAIL`/`NXDOMAIN`/`NOTIMP`/`REFUSED`）、`AAAA` 透传、独立日志开关 |
| `platforms.go` | 版本化 13 游戏平台目录、`resolvePlatformDecision` 统一策略计算、`/api/v1/platforms/simulate` 模拟器、`hosts`/`dnsmasq` 导出 |
| `downloads.go` / `repair.go` | 独立流量计量、逐请求真实状态码（`304`/`412`/`416`）与独立切换计数、流中分段补偿 |
| `ext_bridge.go` | 仅转发允许清单内的扩展请求 |
| `selection.go` / `selection_all.go` | 地址库、单批与全量测速、结果应用、命中验证 |
| `dashboard.go` / `monitoring.go` / `dashboard.html` | 内嵌三语网页管理台与 `/api/v1/*` 结构化接口、白名单递归脱敏诊断导出 |
| `internal/extsvc/` & `cmd/xbox-proxy-ext/` | 可选扩展服务实现与守护进程入口 |
| `review_regression_test.go` / `protocol_and_streaming_test.go` | 11 项外部审查回归测试、真实协议层覆盖测试及 8/16 并发 × 32 MiB 流式故障测试 |
| `scripts/verify-all.sh` / `tests/soak.sh` | 默认离线无副作用统一验证入口（输出机器可读 JSON 与摘要）及可配置时长（含 `24h`）长稳浸泡脚本 |

---

## 4. 标准离线验证与长测命令

```sh
# 1. 一键运行默认离线全套验证（历史回归 + go vet + 覆盖率 + 默认/86MiB/128MiB 12轮乱序 -race + 前端校验 + 打包校验 + 短浸泡）
XBOX_VERIFY_SOAK=120s sh scripts/verify-all.sh

# 2. 运行 8 与 16 并发 × 32 MiB 大文件流式故障注入校验（128 MiB 内存软上限）
GOTOOLCHAIN=local GOPROXY=off GOMEMLIMIT=128MiB go test -v -count=1 -run '^TestStreaming8And16Workers32MiBWithFaults$' .

# 3. 离线构建双架构镜像并验证 RouterOS 渲染、离线部署助手、Compose 冒烟及 1/2/3/4/8 源地址实际接收核对
XBOX_CA_BUNDLE=/etc/ssl/cert.pem XBOX_CA_SHA256="$(shasum -a 256 /etc/ssl/cert.pem | awk '{print $1}')" ./build.sh
python3 -B -m unittest discover -v -s tests
node tests/assistant.mjs
sh tests/smoke.sh
sh tests/multiline.sh

# 4. 独立实验机执行完整 24 小时隔离稳定性长测
sh tests/soak.sh 24h
```

> **历史记录**　以下内容保留原移植阶段的设计与验证记录。第九候选版已移除文件回传、商店搜索比价、设备和磁盘工具。当前范围见[节点优选](NODE-SELECTION.md)和[部署手册](DEPLOYMENT.md)。

# Xbox Download Proxy 测试体系与验收规范

本文档定义 Xbox Download Proxy 的离线自动化验证体系、77 项功能逐项验收标准（对应 77项开发验收跟踪表.csv）及长稳压测门禁。所有默认自动化测试均在**零外网依赖、无现网副作用**的本地隔离环境中执行，并保留历史特征化记录 [baseline-result.txt](architecture/baseline-result.txt)。

---

## 1. 统一离线验证与分层执行入口

1. **快速统一离线门禁（`scripts/verify-all.sh`）**：
   - 设置 `GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=4` 阻断外部拉包；
   - 运行历史基线对比与核心回归脚本 `sh docs/architecture/verify.sh` 及 `go vet ./...`；
   - 统计全包语句覆盖率（`go tool cover -func`）并与审查基线 `66.3%` 对比；
   - 在默认、`GOMEMLIMIT=86MiB`、`GOMEMLIMIT=128MiB` 三档内存软限制下分别执行 3 轮固定种子（`-shuffle=1798513108961262000`）乱序 `-race` 测试，再执行 3 轮随机种子（`-shuffle=on`）`-race` 测试（共 12 轮全包竞态回归）；
   - 执行内嵌三语网页离线校验（`node tests/dashboard_ui.mjs`）与可重现打包/CA 证书包校验（`tests/test_packaging.py`）；
   - 执行短周期故障注入浸泡（默认 `15s`，可通过 `XBOX_VERIFY_SOAK=120s` 调整），并输出机器可读 JSON 报告与退出码。
2. **双架构容器与多源出口核对**：
   - 离线构建 `linux/amd64` 与 `linux/arm64` 镜像（`./build.sh`）；
   - 执行 RouterOS 预检渲染单测（`tests/test_routeros.py`）与离线部署助手测试（`node tests/assistant.mjs`）；
   - 验证非特权身份（`65534:65534`、`read-only`、`cap-drop ALL`、`256m`）、同容器重启与重挂 `/state` 卷恢复 DNS 监听及 `-check` 健康检查；
   - 执行 `sh tests/multiline.sh` 在 `1, 2, 3, 4, 8` 源地址拓扑下由独立模拟上游核对实际接收的内核 TCP 源地址；
   - 执行 `sh tests/smoke.sh`、端口占用保护与 `./deploy/install.sh --rollback` 故障升级回退演练。
3. **大文件并发流与 24 小时隔离长稳（`tests/soak.sh`）**：
   - `TestStreaming8And16Workers32MiBWithFaults`：在 `GOMEMLIMIT=128MiB` 下执行 8 与 16 并发工作协程，每协程流式传输完整 `32 MiB` 合成对象（禁止整包缓存在内存），注入同线换节点、整线冷却、慢速切线、错误 `ETag` 拒绝、配置热更新与扩展离线，逐文件核对 32 MiB 完整 SHA-256；
   - `sh tests/soak.sh 24h`：在专用隔离容器或虚拟机中连续运行至少 24 小时，记录真实起止时间、连续采样与收敛后堆内存/协程数（未满 24 小时墙钟时间一律如实标记为未完成，严禁将短测或启动长测冒充 24 小时通过）。

---

## 2. 外部审查复现转回归矩阵（11 项 `TestReview*` + 新增专项回归）

| 用例名称 | 覆盖问题与明确断言要求 |
| --- | --- |
| `TestReviewPlatform` | 国际站设为 `direct` + 首选 `line-2` + 国内禁用时，原始域名动作优先生效（零代理字节），不误由 `line-1` 换源代理；启用代理与 `StrictLine` 时严格锁定 `line-2` |
| `TestReviewLocal` | 异目录同名文件遇不匹配 `If-Match` 严格返回 `412`（不再误回传 `200` 与错误内容）；精确路径匹配返回 `206`；撤销授权后立即停止本地读取 |
| `TestReviewTasks` | 上游或本地返回 `304`、`412`、`416` 时任务记录真实 HTTP 状态码与 `0` 交付字节（不再误记 `503 failed`），逐请求独立统计切换次数 |
| `TestReviewStore` | 等量规则替换地址时差异预览逐条列出旧值与新值；主文件损坏从 `.prev` 自愈后再次保存绝不把损坏文件拷入 `.prev`；重启回退准确还原上一有效版本 |
| `TestReviewLargeImport` | 500 条 hosts 规则预览未确认零落盘，确认应用后持久化文件（`> 64 KiB`）冷启动重读 100% 成功，超限或故障整批回退上一版 |
| `TestReviewAssociation` | 同名不同商品 `9PRODUCT0001` 绝不关联 `9PRODUCT0002` 的安装包；缺少 `ProductID` 的扫描包仅进入 `candidatePackages` 候选提示 |
| `TestReviewPauseDrain` / `Expire` / `Authority` / `Suffix` / `StaticExport` | 暂停排空在途 `206` 且新单 `503`、临时首选到期恢复、五种条件头与签名参数保留原域、通配后缀防相似域名误命中、静态导出幂等与丢失语义告警 |
| 新增专项回归 | DNS 端口占用返 `409` 保活旧监听、容器重启恢复 DNS 监听与桥接 `-check`、浏览器 `GET /api/v1/ext/rules` `200`、脏工作树默认拒打包、缺失/篡改 CA 证书包拒构建 |

---

## 3. 回归准入与诚实报告红线

- 严禁删除失败断言、强制跳过用例、单纯放大超时或关闭内存压力保护来换取测试通过。
- 本地回环或内存模拟吞吐量仅用于验证无锁竞争与流式开销，**严禁在报告中等同于成都现场真实宽带下载速度**。
- 涉及真实 Windows 网卡、系统 `hosts`、注册表、物理磁盘/USB、桌面托盘或 RouterOS 实机启动策略的项目，在仅完成模拟后端与可丢弃虚拟介质测试前，必须标记为 `受外部条件限制` 并写明实机复核步骤。

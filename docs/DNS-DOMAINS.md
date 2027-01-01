# 条件转发域名清单

清单覆盖项目内置六个地址组，按完整域名去重。两组 Akamai 共享八个域名。本表不包含登录、认证或系统更新域名。

| 地址组 | 完整域名 | 支持范围 |
|---|---|---|
| Xbox 中国一组 | `assets1.xboxlive.cn` | 可转发及优选 |
| Xbox 中国一组 | `assets2.xboxlive.cn` | 可转发及优选 |
| Xbox 中国一组 | `d1.xboxlive.cn` | 可转发及优选 |
| Xbox 中国一组 | `d2.xboxlive.cn` | 可转发及优选 |
| Xbox 中国二组 | `dlassets.xboxlive.cn` | 可转发及优选 |
| Xbox 中国二组 | `dlassets2.xboxlive.cn` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `assets1.xboxlive.com` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `assets2.xboxlive.com` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `xvcf1.xboxlive.com` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `xvcf2.xboxlive.com` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `d1.xboxlive.com` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `d2.xboxlive.com` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `dlassets.xboxlive.com` | 可转发及优选 |
| Akamai 一组、Akamai 二组 | `dlassets2.xboxlive.com` | 可转发及优选 |
| 微软商店 | `tlu.dl.delivery.mp.microsoft.com` | 仅响应检查，未纳入条件转发 |
| 微软商店 | `dl.delivery.mp.microsoft.com` | 仅响应检查，未纳入条件转发 |
| 微软商店 | `emdl.ws.microsoft.com` | 仅响应检查，未纳入条件转发 |
| PlayStation | `gst.prod.dl.playstation.net` | 测速专用，解析时沿用上游 |
| PlayStation | `gs2.ww.prod.dl.playstation.net` | 可转发，优选需启用 PlayStation 平台 |
| PlayStation | `zeus.dl.playstation.net` | 可转发，优选需启用 PlayStation 平台 |
| PlayStation | `ares.dl.playstation.net` | 仅响应检查，未纳入条件转发 |
| PlayStation | `poseidon.dl.playstation.net` | 仅响应检查，未纳入条件转发 |

[可选的网页写入桥接及权限说明](CROSS-POOL-ROUTEROS.md)

## 管理页生成命令

1. 管理员登录后打开「DNS 优选 → 域名清单与命令」。使用「已保存」读取最近载入的策略，或使用「页面勾选」预览未保存草稿。
2. 可以搜索域名，按地址组选中筛选结果。筛选保留其他组的勾选，清空可重新选择。完整表格包含 22 项，规则生成只接受其中 17 项。
3. 导出精确域名文本或完整表格，按需复制测试 Mac 查询及 RouterOS 预检。测试 Mac 的查询会直接发往所示端口，需在可信范围内。
4. 建议在同一组选项下同时保存禁用规则和回退脚本。生成、复制和下载均不会保存策略或执行命令。撤销时应使用原计划的回退文件。
5. 正式启用前，核对实际解析入口、Fake-IP 排除、路由器发包源地址和防火墙。条件转发须已保存且监听有效，路由器实际源地址须属于可信范围。只允许测试电脑的试点请保留禁用。

命令仅匹配完整名称，端口转换只针对路由器发往指定容器的查询。启用后，计划任务每 30 秒检查首个域名并切换本组转发，不能检测所有域名异常，也不保证缓存立即更新。使用前在目标版本的隔离环境核对脚本、权限和规则顺序。

域名来源为本项目的 `sweepHosts` 和 `dnsHosts`。参考 [XboxDownload](https://github.com/skydevil88/XboxDownload)、[MikroTik DNS](https://manual.mikrotik.com/docs/network-management/dns/)、[地址转换](https://manual.mikrotik.com/docs/firewall-and-quality-of-service/firewall/nat/) 和 [脚本参考](https://manual.mikrotik.com/docs/developer-guides/scripting/)。

## 回退和清理

- 「回退所选域名组合」只移除当前容器地址、端口和域名组合对应的计划。优先使用安装时同批导出的回退文件。
- 「清理前预览」只列出此地址和端口下由命令生成器标记的定时检查、精确转发和端口转换。请先在路由器核对输出并备份。
- 「清理此端点的历史规则」使用相同筛选条件，忽略域名选择，包含已启用的组合。它先移除定时任务，再移除转发和端口转换。保留其他端点、容器、访问控制、原有解析配置与缓存。重复运行时会跳过已删除的条目。
- 复制、下载和手动执行脚本与网页桥接分开。更改过标记、目的地址或规则类型的条目可能需要人工核对。更换容器地址前请保留旧端点的清理文件。

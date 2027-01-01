## Xbox Download Proxy v1.2.0

RouterOS 单线新装可直接在线完成，不依赖桌面管理服务。支持 x86_64 与 arm64，初始仅测速，默认不开机自启，不接管现网解析和游戏下载。

- [一行安装命令](https://github.com/qingforge/xbox-download-proxy/releases/download/v1.2.0/install.txt) · [一行卸载命令](https://github.com/qingforge/xbox-download-proxy/releases/download/v1.2.0/uninstall.txt) · [准备条件、权限与回退](https://github.com/qingforge/xbox-download-proxy/blob/v1.2.0/docs/ROUTEROS-FRESH.md)
- 新安装可在网页 RouterOS 管理页检查稳定版、预览和确认升级。升级会短暂中断服务，保留上一版并在健康检查失败时尝试回退。旧试点版本不能覆盖安装。
- 保留单线及多线测速、按域名选择节点、地址库同步和三种域名服务模式。请先验证再单独配置流量入口。
- RouterOS 离线安装使用 Xbox-Download-Proxy-offline.zip 与 ROUTEROS-SHA256SUMS。Docker 使用 ghcr.io/qingforge/xbox-download-proxy:v1.2.0 或普通归档与 SHA256SUMS。

参考 [skydevil88/XboxDownload](https://github.com/skydevil88/XboxDownload)。许可采用 MIT + NO CLAUDE 1.0。

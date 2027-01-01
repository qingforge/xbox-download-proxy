# 在 RouterOS 从零安装 Xbox Download Proxy

面向单线新装，支持 x86_64 和 arm64。路由器自行从 GitHub Releases 下载所需文件。无需桌面常驻程序、Docker 主机或外部管理服务。已有试点版本不可覆盖安装，此流程也不会迁移旧桥接。

## 开始前

在 RouterOS 终端检查系统、软件包与设备模式。

```routeros
/system/resource/print
/system/package/print where name="container"
/system/device-mode/print
```

- 本地验证环境为 RouterOS 7.25.2 x86_64 虚拟机。arm64 已构建和检查归档，尚未在对应硬件上验证。请使用支持文件分块读取、SHA-512、证书信任范围及容器资源限制的版本。
- 安装与系统同版本的 container 软件包并启用容器设备模式。若缺少这些条件，请先按 [MikroTik 官方说明](https://manual.mikrotik.com/docs/containers/) 准备，涉及物理确认或重启时安排维护窗口。脚本不会自动重启系统。
- 至少 256 MiB 可用内存和 160 MiB 根目录可用空间。根目录须适合持久写入。系统时钟正确，路由器可通过 HTTPS 访问 GitHub 和发布附件跳转地址，并能验证其证书。
- 主路由表中只有一个活动默认出口，接口名称只含字母、数字、下划线和连字符。172.29.253.0/29 可独占。请先备份配置，确认没有同名容器、脚本、文件、地址表或防火墙链。
- 从一台直连局域网、在 IPv4 邻居表中有完整记录的设备登录。多个管理地址同时在线或通过二层连接时，先在同一会话用 `:global xboxClient "192.168.88.23"` 指定设备，替换为真实内网地址。

## 一次粘贴安装

1. 在 [GitHub 最新稳定版](https://github.com/qingforge/xbox-download-proxy/releases/latest) 下载并阅读 [install.txt](https://github.com/qingforge/xbox-download-proxy/releases/latest/download/install.txt)。核对仓库和版本，用有管理权限的终端粘贴文件内整行命令。无需上传镜像。
2. 命令固定版本和脚本 SHA-512。脚本识别架构，下载对应的 xbox-x86_64.tar 或 xbox-arm64.tar，检查长度和分块摘要后执行内置安装程序。该程序创建隔离接口、访问规则、状态卷、非特权容器、证书和管理调度任务。成功后清理在线临时文件。不要在执行时重复粘贴。
3. 从指定设备打开 [管理页](https://172.29.253.2:18443/dashboard/)。对照 RouterOS 容器日志中的 Management certificate SHA-256 核实证书。管理员令牌位于 Container → Envs → xbox-proxy → XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN。不要将令牌、证书私钥或目录备份公开。
4. 核对容器运行、桥接在线、仅测速、开机自启关闭。管理端口 18443 和测试解析端口 1053 的入口按设备地址、网卡地址与接口限制。仅测速时域名服务不对外答复。不会写入现网域名规则或引流游戏流量。自动同步依赖容器能访问地址库来源，下载失败请在节点页检查状态。

脚本和调度任务只授予 read、write、test、ftp 四项策略。ftp 用于 RouterOS 将下载结果保存到文件，不会启用 FTP 服务。管理桥接每 10 秒从固定容器轮询受限操作。使用 HTTPS 保护发布清单，镜像按 32768 字节分块，逐块将上次小写十六进制摘要（首块为空）和当前原始字节拼接后计算 SHA-512。该检查可发现损坏，信任根仍为发布仓库和 HTTPS。离线文件另有 SHA-256 清单。

## 网页升级与回退

打开网页内的 RouterOS 管理页，选择「在线升级 → 检查更新」。核对目标版本、架构、大小和镜像标识，空闲后在预览有效期内确认。只接受更新的稳定版，确认后重新核对清单。下载与解包时旧版继续运行。切换前再次检查任务和镜像，期间请勿发起新任务。

切换期间网页会短暂断开，随后自动重连。确认版本和心跳后刷新网页。配置、令牌、证书及原自启设置沿用，上一版以 xbox-previous 停用保留。下一次升级会清掉这一备份。若新版无法通过版本与加密健康检查，脚本尝试重启原容器。该回退不恢复配置文件，升级前请另行备份 xbox-state。断电、系统故障或脚本被中断时，请先检查容器状态、系统日志及 xbox-state/upgrade-status.txt，禁止同时启动两个容器。升级仅更换应用镜像，保留已有 RouterOS 脚本，跨安装协议变更以对应版本说明为准。

## 卸载

先在管理页撤销项目域名规则和临时放行，恢复测试访问。等待下载、测速和升级结束，关闭管理标签。下载对应版本的 [uninstall.txt](https://github.com/qingforge/xbox-download-proxy/releases/latest/download/uninstall.txt)，核对后在终端粘贴整行。若提示桥接忙，等本轮任务结束再试。

卸载按安装标记、镜像与目录核实目标，清除本项目容器、调度任务、相关网络规则、挂载、证书和环境变量。保留私有 xbox-state 目录及手工上传文件。重装前安全备份并移走保留目录。若标记不符或发现残余容器，保留隔离规则并先查明原因。

## 离线备选

下载同版本 Xbox-Download-Proxy-offline.zip 并根据 ROUTEROS-SHA256SUMS 核验。解压并核对包内 SHA256SUMS，将对应架构目录内 xbox.tar 和 install.rsc 上传到 RouterOS 根目录，执行 `/import file-name=install.rsc`。卸载时可上传同目录 uninstall.rsc 并执行 `/import file-name=uninstall.rsc`。普通 Docker 归档不能替代原生安装包。

参考 [skydevil88/XboxDownload](https://github.com/skydevil88/XboxDownload)。许可见 LICENSE 和 NOTICE。

## Xbox 单线与多线下载代理

- 省略源地址即可使用默认出口，填写一个源地址可固定单线。配置 2 至 8 个源地址时，自动启用多线测速、调度和故障切换。
- 新增可选的只读网页，默认关闭。可查看各线速率、流量、排队、冷却倒计时和分段切换次数。
- 旧版三地址配置继续可用，响应头和日志改用按顺序编号的线路名称。

### 一键启动

下载下方文件名以 `-kit.zip` 结尾的完整离线安装包。解压后在 xbox-download-proxy 目录执行以下命令。需要 Docker Compose。

```sh
./deploy/install.sh --offline
```

需要网页时，可在上述命令末尾添加 `--dashboard`，然后在本机打开 `http://127.0.0.1:18080/dashboard/`。使用 GitHub 容器镜像仓库时，镜像名为 `ghcr.io/qingforge/xbox-download-proxy:v0.2.0`。

多线部署请先阅读[配置说明](https://github.com/qingforge/xbox-download-proxy#线路配置)。离线包内的 `dist/deploy.html` 可生成 Linux 和 RouterOS 安装命令。RouterOS 需要空闲的专用虚拟以太网接口和已配置的选路与隔离规则。安装器经过模拟验证，尚未在空白 RouterOS 上全流程验收。

### 参考与许可

感谢 [skydevil88 的 Xbox下载助手](https://github.com/skydevil88/XboxDownload) 提供下载域名映射和公开测速路径的参考。本项目使用 Go 独立实现，以 [MIT + NO CLAUDE 1.0](https://github.com/qingforge/xbox-download-proxy/blob/main/LICENSE) 许可公开源码。

## Xbox 三线择优下载代理

本版支持中国电信、中国联通和中国移动三条线路的按需测速、排队、节点评分与断流续传。默认只对本机开放显式下载代理，不改动现网域名解析或游戏机配置。

### 一键启动

下载下方文件名以 `-kit.zip` 结尾的完整离线安装包。解压后在 xbox-download-proxy 目录执行以下命令。需要 Docker Compose。

```sh
./deploy/install.sh --offline
```

三线部署请先阅读[配置说明](https://github.com/qingforge/xbox-download-proxy#三线前提)。离线包内的 `dist/deploy.html` 可生成 Linux 和 RouterOS 安装命令。RouterOS 需要空闲的专用虚拟以太网接口和已配置的选路与隔离规则。安装器经过模拟验证，尚未在空白 RouterOS 上全流程验收。

### 参考与许可

感谢 [skydevil88 的 Xbox下载助手](https://github.com/skydevil88/XboxDownload) 提供下载域名映射和公开测速路径的参考。本项目使用 Go 独立实现，以 [MIT + NO CLAUDE 1.0](https://github.com/qingforge/xbox-download-proxy/blob/main/LICENSE) 许可公开源码。

# Xbox Download Proxy

An explicit HTTP download proxy for selected public Xbox download servers. It can run with the default route or one to eight source-routed IPv4 paths. The scheduler uses recent measurements, active requests and short node penalties. [中文文档](README.md)

This experimental project does not change DNS, policy routes or device settings. It rejects CONNECT, credentials, cookies, non-allowlisted domains and multiple ranges. HTTP cannot authenticate the origin. Never use this service as a replacement for publisher signature checks.

## Reference and license

Thanks to [Xbox Download Assistant by skydevil88](https://github.com/skydevil88/XboxDownload) for documenting the download domain mapping and the [XboxCn1-1 public test file](https://github.com/skydevil88/XboxDownload/blob/9867f2429e6d916f6370144f10fdb3f43d7929a1/XboxDownload/Models/SpeedTest/SpeedTestDataBuilder.cs#L39-L44). This independent Go implementation handles connection selection, verification and range recovery. It does not bundle the reference project’s application, source files or address lists.

Source is available under the [MIT + NO CLAUDE License, version 1.0](LICENSE). Commercial use is permitted for eligible recipients, subject to the exclusions in the license. See the [license template](https://github.com/the-shop/mitnc/blob/8dea197056e82416279401cd7223d6ff8ad0f198/versions/MITNC-1.0/LICENSE) and [third-party notices](NOTICE).

## Local Docker preview

For the offline kit, unzip the [installation archive](https://github.com/qingforge/xbox-download-proxy/releases/download/v0.2.0/xbox-download-proxy-v0.2.0-kit.zip) and run `./deploy/install.sh --offline` inside xbox-download-proxy/ with Docker Compose. The kit includes both images and dist/deploy.html.

To build from source with Docker Compose and Go 1.23+ installed, run

```sh
./deploy/install.sh --build
```

The preview binds the host port to loopback and uses one default route. It asks two public resolvers for IPv4 records. When both return no usable public addresses it can ask AliDNS via HTTPS. Use XBOX_DOWNLOAD_PROXY_ENCRYPTED_LOOKUP_FALLBACK=0 to disable that preview fallback. There is no scheduled idle benchmark.

Once published, use `./deploy/install.sh` for the versioned GitHub Container Registry image, `--release` for the matching GitHub Release, or `--offline` with the image archive and SHA256SUMS in dist/. Stop with `docker compose down`.

```sh
curl -fsS --noproxy '' -x http://127.0.0.1:18080 -r 0-1048575 \
  -D - -o xbox-download-proxy-sample.bin http://assets1.xboxlive.com/Z/routing/extraextralarge.txt
```

Expect 206 and a 1 MiB response. The initial path is visible in Xbox-Download-Proxy-Connection. Xbox-Download-Proxy-Server is the initial node.

## Optional dashboard

Add `--dashboard` to the Docker or RouterOS installer, or set `XBOX_DOWNLOAD_PROXY_DASHBOARD=1`. It is off by default. Open [the dashboard](http://127.0.0.1:18080/dashboard/) on the allowed client, substituting the actual listener address and port. The read-only page and `/dashboard/status` share the proxy port and client restriction. Keep this unencrypted listener private.

The browser samples delivered bytes every two seconds. The one-minute chart excludes benchmark traffic. Totals reset on restart. Viewing the dashboard does not initiate probes. Pausing updates leaves downloads running.

## Single and multiple connections

Set the listener and client addresses. Omit XBOX_DOWNLOAD_PROXY_SOURCES for the default route. A single source binds both name resolution and downloads without cross-line probes. Two to eight comma-separated source addresses enable dynamic scheduling and failover. All addresses must be distinct. Confirm each source uses its designated connection for both DNS and HTTP. Enforce egress isolation, NAT and source restrictions in your network. The client IP must match the TCP peer. The proxy never configures those prerequisites.

Example with three Linux source routes

```sh
export XBOX_DOWNLOAD_PROXY_LISTEN=172.24.8.2:18080 XBOX_DOWNLOAD_PROXY_CLIENT=192.168.50.17
export XBOX_DOWNLOAD_PROXY_SOURCES=172.24.8.3,172.24.8.4,172.24.8.5
./deploy/install.sh --host --build
```

Existing three-address configurations still work. Response headers and logs now use line-1 through line-8 in configuration order. Multi-line probes can read up to 8 MiB per connection per 90-second window. Transfers over 8 MiB can resume single HTTP ranges across connections if strong entity tags and the complete range metadata agree. An embedded reference manifest applies only to the known public benchmark. The code never combines arbitrary unverified objects.

For RouterOS prepare the Container package, device mode, storage and an unused dedicated virtual Ethernet interface with one listener address plus one address per specified source. Use a verified host key and OpenSSH public-key authentication. From the local project, run this preflight with your own addresses.

```sh
python3 deploy/routeros.py --router my-router --disk disk1 --veth veth-xbox-download-proxy \
  --listen 172.24.8.2 --client 192.168.50.17 --sources 172.24.8.3,172.24.8.4,172.24.8.5 --dist dist
```

Add `--apply` to install and start. The installer does not take over occupied interfaces or overwrite an existing deployment. Review partially created resources on failure. Boot startup stays off. Stop the created instance in WinBox to withdraw the service. Keep the network prerequisites intact. The SSH installer is tested using simulated RouterOS responses, not a fresh physical deployment. The offline HTML assistant can also generate a WinBox terminal command.

Xbox Download Proxy is independent of Microsoft and Xbox. Use only for permitted public downloads.

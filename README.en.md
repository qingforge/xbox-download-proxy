# Xbox Download Proxy

[Network-wide DNS modes and RouterOS deployment](docs/DNS-PREFERENCE.md) · Standalone DNS, exact conditional forwarding and benchmark-only operation. Clients share a trusted subnet policy. Local loopback is the default. Daily background sampling is optional.

A lightweight, containerized explicit HTTP download proxy and embedded offline web management platform for allowlisted public game download domains. It supports the default route, a single bound source IPv4 address, or automatic dynamic scheduling across 2 to 8 independent WAN connections on Linux and RouterOS v7. [中文文档](README.md)

For a new single-WAN RouterOS setup, review the [requirements](docs/ROUTEROS-FRESH.md), then paste the [install command](https://github.com/qingforge/xbox-download-proxy/releases/latest/download/install.txt) in Terminal. The router downloads the x86_64 or arm64 archive and starts in benchmark-only mode. Check for upgrades in the RouterOS web panel. The [uninstall command](https://github.com/qingforge/xbox-download-proxy/releases/latest/download/uninstall.txt) preserves private state.

[Architecture](docs/ARCHITECTURE.md) · [Historical feature matrix](docs/FEATURE-MATRIX.md) · [Deployment & Rollback](docs/DEPLOYMENT.md) · [Test Report](docs/TEST-REPORT.md) · [Development Guide](docs/DEVELOPMENT.md)

In the test center, filter all address groups by province, city and network operator, then adjust individual groups. Save the test configuration to restore it after reload or sign-in. Restoring preferences only refreshes the traffic estimate. Starting a test requires confirmation.

New tests default to one available exit. Saved selections keep their original exits. Each domain ranks the three fastest address and exit pairs again using the median of three additional reads. A failed pair cools down independently for 30 seconds, 5 minutes or 30 minutes. The optional first-block check uses the selected pair only for that internal request. The download monitor reports both end-to-end and transfer rates. [Selection guide](docs/NODE-SELECTION.md)

## Security Boundaries

The core container runs unprivileged (`USER 65534:65534`, `read_only: true`, `cap_drop: [ALL]`, `256 MiB` hard memory cap). It never installs client root certificates, never modifies host DNS or policy routes, rejects `CONNECT` tunnels, credentials, cookies, and non-allowlisted domains, and enforces fail-closed bearer authentication whenever management control mode (`--control`) is enabled. HTTP cannot authenticate upstream origins; never use this proxy as a substitute for publisher package signature checks.

## Reference and License

Thanks to [Xbox Download Assistant by skydevil88](https://github.com/skydevil88/XboxDownload) ([v3.0.3](https://github.com/skydevil88/XboxDownload/tree/b7d140782705f39cfbc06732916933298bc70e35)) for documenting game download domain mappings and public benchmark paths. This project is an independent Go and zero-CDN embedded web implementation and does not bundle upstream binaries, source files, or private server lists.

Available under the [MIT + NO CLAUDE License, version 1.0](LICENSE). See [NOTICE](NOTICE) for third-party notices.

## Runtime components

1. **Core Service (`xbox-download-proxy`)**: Standalone Go service for RouterOS v7 / Linux containers providing 1–8 line scheduling, same-request multi-node retry, 4-tier fault isolation, strong-ETag / SHA-256 mid-stream range recovery, 13 platform policies, transactional DNS test sandbox, and clean `.prev` dual-snapshot config persistence.
2. **Embedded Web Management Platform (`dashboard.html`)**: Five main views for domain selection, node inventory, test plans, download monitoring and settings. New views primarily use Simplified Chinese. Existing language options remain available alongside Light / Dark / System themes, config diff preview, rollback, and `390px` mobile layout.
3. **Optional extension service** for rules, download totals, opt-in node sharing and upgrade planning. The independent [catalog sync script](scripts/sync-node-catalog.py) handles scheduled refreshes.

The [full catalog test](docs/NODE-SELECTION.md) previews traffic across six groups and tests eligible IPv4 nodes per domain on one or more connections. Microsoft Store checks record responses only. IPv6 entries remain visible. Running a test never applies its results.

## Quick Start, Rollback & Offline Verification

For local control mode, the installer uses https://127.0.0.1:18443/dashboard/ and a separate download port. Verify the management certificate through a trusted channel. Keep each rollback archive alongside its trusted `SHA256SUMS`. Automatic probes and the resolver listener start disabled on new configurations. See [deployment notes](docs/DEPLOYMENT.md).

The single authoritative version source is [VERSION](VERSION) (`v1.2.0`).

```sh
# Check the extracted offline kit without starting services
python3 -B deploy/verify_offline.py

# Start the local read-only dashboard using the bundled image
./deploy/install.sh --offline --dashboard

# Start authenticated control dashboard (fail-closed: requires >=16 char admin token)
export XBOX_DOWNLOAD_PROXY_ADMIN_TOKEN="$(openssl rand -hex 24)"
./deploy/install.sh --offline --control

# Roll back to a previous verified image archive while preserving /state settings
./deploy/install.sh --control --rollback releases/v1.2.0/xbox-download-proxy-v1.2.0-arm64.tar

# Run unified zero-network offline verification suite
XBOX_VERIFY_SOAK=120s sh scripts/verify-all.sh
```

See [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md) for Linux multi-WAN host networking, RouterOS v7 SSH / WinBox offline assistant instructions, pre-pilot isolation checklist, conservative stop criteria, and rollback procedures.

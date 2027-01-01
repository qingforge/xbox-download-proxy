# Changelog

## v1.2.0-rc.1 · Local candidate

Network-wide DNS preferences support standalone, conditional and benchmark-only modes. The new optional daily measurement ranks same-line candidates by verified sample consistency. The RouterOS installer can provision scoped DNS and HTTPS management on a prepared interface. The separate gateway handoff generator emits disabled rules and a rollback file for lab review. See [DNS deployment](DNS-PREFERENCE.md) and [local checks](DNS-VALIDATION.md).

## v1.0.0-rc.3 · Local candidate

A truncated download no longer blocks unrelated files on the same host. Requests coordinate recovery after a connection or resolver outage. See the isolated verification procedure.

## v1.0.0-rc.2 · Local candidate

See verification notes for the configuration, resolver, download integrity, management and packaging fixes.

All notable changes to **Xbox Download Proxy** are documented in this file.

---

## [v1.0.0-rc.1] - P0/P1 Hardening, 77-Item Modular Implementation & Dual-Arch Acceptance Candidate (Local Only)

> **Release Status**: Local pre-pilot candidate on branch `development/web-management`. Not pushed to remote repository or container registry; Chengdu RouterOS field deployment not executed.

### Fixed (All 6 P0 Blockers & All 6 P1 Correctness/Stability Issues)
- **P0-01 Unified Pre-Mapping Platform Policy & Strict Line Routing (`platforms.go`, `main.go`, `dispatch.go`, `repair.go`)**: Evaluated platform enablement, action (`proxy` / `direct` / `redirect` / `observe` / `deny`), `PreferredLine`, `LinePriorities`, and `StrictLine` against the **original request host** before `.com -> .cn` internal mapping, validating target platform authorization and unifying `/api/v1/platforms/simulate` with live `ServeHTTP`.
- **P0-02 Transactional `ConfigStore`, 500-Rule Capacity & Clean `.prev` Rotation (`store.go`, `settings.go`)**: Unified write/load decoding at `512 KiB` (`>= 500` DNS rules), rotated `.prev` strictly from validated pre-existing disk files (preventing corrupted files from polluting backups after self-healing), rejected ambiguous duplicate DNS rule keys, and implemented normalized rule-key diffs.
- **P0-03 Transactional DNS Listener Pre-Bind, Container Restart Recovery & RFC 1035 RCODEs (`dns_service.go`, `doh_ext.go`, `route.go`, `main.go`)**: Pre-bound UDP+TCP sockets prior to committing settings (`409` on port conflict while preserving existing listener), restored persisted DNS listener in `bootstrapState`, upgraded `-check` (`/healthz`) to probe active DNS listeners and allow container bridge self-checks, returned `NOTIMP(4)` on `SRV`/`HTTPS` and `NXDOMAIN(3)`/`SERVFAIL(2)` on upstream errors, implemented real IPv6 `passthrough`, enforced `DoHMode=strict` zero-plaintext priority, and separated `Log` from `DNSQueryLog`.
- **P0-04 Exact Local Loopback Identity, Conditional Headers & Queue Gating (`downloads.go`, `main.go`)**: Replaced unsafe basename fallback with exact relative path or unique `(ContentID, Version)` matching behind `s.slots`, added full `If-Match`/`If-None-Match`/`If-Modified-Since`/`If-Unmodified-Since`/`If-Range` handling (`304`/`412`), mid-transfer stat immutability guards, and explicit I/O error accounting.
- **P0-05 Reproducible Version Source, Offline CA Verification, Dirty-Worktree Kit Guard & Rollback (`VERSION`, `build.sh`, `deploy/kit.py`, `deploy/install.sh`, `deploy/routeros.py`)**: Unified `VERSION` across all scripts, verified `dist/cacert.pem` SHA-256 before `binaries` exits (supporting offline `XBOX_CA_BUNDLE`), blocked `deploy/kit.py` from silently mixing dirty binaries with stale `HEAD` source (adding `--snapshot-dev` with `SOURCE-MANIFEST.sha256`), and added verified `./deploy/install.sh --rollback`.
- **P0-06 Fail-Closed Management Auth, Dedicated TLS Listener & Instant Revocation (`security_tls.go`, `monitoring.go`, `ext_bridge.go`, `main.go`)**: Enforced fail-closed writes in `control` mode when zero tokens are configured, locked remote `ExtensionURL` to deployment environment variables to prevent SSRF, and added optional TLS 1.2+ management listener (`XBOX_DOWNLOAD_PROXY_MGMT_LISTEN`), live certificate rotation, 30-day expiry warnings, and instant token/device revocation.
- **P1-01..P1-06 Scheduler, Telemetry, Extension Bridge, Package Association, 3-Locale UI & Race/Memory Determinism**:
  - Separated SHA-256-verified schedulable node scores from `diagnosticOnly` probes and bound probe cancellation handles to unique `jobID`s (`nodes.go`).
  - Recorded exact `304`/`412`/`416` task statuses, per-request isolated mid-stream handover counts, and 5 distinct traffic buckets (`main.go`, `downloads.go`, `dashboard.go`).
  - Fixed browser `GET /api/v1/ext/rules` returning `200` (vs `403`), wired atomic rule bundle publishing into Core `ExtRules`, and connected `VerifyMirrorIdentity` into the live download path (`ext_bridge.go`, `main.go`).
  - Enforced strict `(Platform, ProductID, ContentID, Version)` package association (`9PRODUCT0001` never mixes `9PRODUCT0002`), unified `64B` header truncation checks, aborted remote scans on non-zero `Content-Range` offsets, switched renames to atomic `os.Link`, and restricted signed links to their authorized origin (`internal/extsvc/`).
  - Delivered a 517-entry `zh-Hans` / `zh-Hant` / `en-US` translation dictionary (`0` residual Han characters on the visible English `system` page in real Chromium) and `390px` mobile layout (`dashboard.html`).
  - Eliminated cross-test background scan races and memory-pressure flakiness across 12 shuffled `-race` runs at default, `86MiB`, and `128MiB` `GOMEMLIMIT` (`dispatch.go`, `queue.go`).

### Added
- **Optional Two-Step Local-PIN Device Helper (`internal/pchost`, `cmd/xbox-proxy-helper`, `device_bridge.go`)**: Paired helper with simulation backend and disposable virtual disk testing for NIC DNS watchdog trial/restore, managed `hosts` section with concurrent edit conflict protection, GamingServices registry backup/restore, and two-step local-PIN-confirmed `55AA <-> 99CC` MBR conversion, disk initialization, USB partitioning, and Appx volume checks.
- **Opt-In Node Sharing, Online Store Search/Collections/FX Refresh & Local Archive SHA-256 Verifier**: Default-OFF node sharing (`>= 20 MiB/s`, 48h dedup, zero game URLs), online/cached Store search with `AbortController` + sequence ordering, collection & FX refresh endpoints, and in-browser local archive SHA-256 verification.
- **Unified Offline Verification & Multi-Line Source-IP Harness (`scripts/verify-all.sh`, `tests/multiline.sh`, `review_regression_test.go`, `protocol_and_streaming_test.go`)**: Single offline verification entrypoint, all 11 `TestReview*` regressions, 8 & 16-worker `32 MiB` streaming fault suite, and 1/2/3/4/8 source-bound egress IP reception checks.

---

## [v0.3.0-rc.2] - Local Handoff Candidate Snapshot (Unpublished)
- Added initial web control mode, basic settings persistence, manual line preference, lookup history, and architecture handoff documents.

---

## [v0.2.0] - Public Baseline (`6af9c08`)
- Unified 1..8 connection scheduling, optional read-only dashboard, AliDNS DoH fallback in default single-line mode, and offline deployment assistant.

---

## [v0.1.0] - Initial Public Release (`8cefda1`)
- Explicit three-line HTTP download proxy for public Xbox CDN domains with SHA-256 / strong-ETag range recovery and RouterOS v7 container installer.

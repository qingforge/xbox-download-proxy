#!/bin/sh
# Unified default-offline, zero-external-network verification entrypoint for Xbox Download Proxy.
# Outputs both human-readable summary and a machine-readable JSON report.
set -eu
cd "$(dirname "$0")/.."

export GOTOOLCHAIN=local
export GOPROXY=off
export GOMAXPROCS="${GOMAXPROCS:-4}"

REPORT_JSON="${XBOX_VERIFY_JSON:-/tmp/xbox-download-proxy-verify-report.json}"
COV_FILE="$(mktemp)"
COV_TXT="${XBOX_VERIFY_COV_TXT:-$(mktemp)}"
if [ -n "${XBOX_VERIFY_COV_TXT:-}" ]; then
  trap 'rm -f "$COV_FILE"' EXIT
else
  trap 'rm -f "$COV_FILE" "$COV_TXT"' EXIT
fi

start_epoch=$(date +%s)
echo "=== [1/7] Running historical characterization & core regression suite (docs/architecture/verify.sh) + go vet ==="
sh docs/architecture/verify.sh
go vet ./...

echo "=== [2/7] Computing statement coverage across all Go packages ==="
go test -count=1 -coverprofile="$COV_FILE" ./...
go tool cover -func="$COV_FILE" > "$COV_TXT"
total_cov=$(awk '/^total:/ {print $3}' "$COV_TXT")
echo "Total statement coverage: $total_cov (audit baseline: 66.3%)"

echo "=== [3/7] Running 3x shuffled race tests (seed 1798513108961262000) under default, 86MiB, and 128MiB GOMEMLIMIT ==="
go test -race -count=3 -shuffle=1798513108961262000 ./...
GOMEMLIMIT=86MiB go test -race -count=3 -shuffle=1798513108961262000 ./...
GOMEMLIMIT=128MiB go test -race -count=3 -shuffle=1798513108961262000 ./...

echo "=== [4/7] Running 3x randomized-seed race tests (-shuffle=on) ==="
go test -race -count=3 -shuffle=on ./...

echo "=== [5/7] Running embedded offline Web UI checks (tests/dashboard_ui.mjs) ==="
node tests/dashboard_ui.mjs

echo "=== [6/7] Running reproducible packaging & CA bundle checks ==="
python3 -B -m unittest discover -v -s tests -p 'test_packaging.py'
python3 -B -m unittest discover -v -s tests -p 'test_installer.py'
python3 -B -m unittest discover -v -s tests -p 'test_dns_deployment.py'
if [ -f "dist/SHA256SUMS" ] && [ -f "dist/deploy.html" ] && [ -f "dist/xbox-download-proxy-$(cat VERSION)-amd64.tar" ] && [ -f "dist/xbox-download-proxy-$(cat VERSION)-arm64.tar" ]; then
  python3 -B -m unittest discover -v -s tests -p 'test_routeros.py'
  node tests/assistant.mjs
else
  echo "Note: dist/SHA256SUMS or dist/deploy.html not yet built; skipping image archive tar checks in fast mode."
fi

SOAK_DUR="${XBOX_VERIFY_SOAK:-15s}"
echo "=== [7/7] Running isolated fault-injection soak ($SOAK_DUR) ==="
sh tests/soak.sh "$SOAK_DUR"

end_epoch=$(date +%s)
elapsed=$((end_epoch - start_epoch))

cat > "$REPORT_JSON" <<EOF
{
  "status": "PASS",
  "version": "$(tr -d ' \t\r\n' < VERSION)",
  "coverage": "$total_cov",
  "baselineCoverage": "66.3%",
  "raceShuffledRuns": 12,
  "memLimitsTested": ["default", "86MiB", "128MiB"],
  "soakDuration": "$SOAK_DUR",
  "elapsedSeconds": $elapsed,
  "externalNetworkUsed": false
}
EOF

echo "=== VERIFY_ALL_SUMMARY: PASS (coverage=$total_cov, elapsed=${elapsed}s, report=$REPORT_JSON) ==="

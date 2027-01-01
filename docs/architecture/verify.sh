#!/bin/sh
set -eu
here="$(cd "$(dirname "$0")" && pwd -P)"
cd -P "$here/../.."
export GOPROXY=off GOTOOLCHAIN=local

if test -d .git; then git describe --always --tags --dirty; fi
go version

# Historical pre-fix characterization outputs remain preserved in baseline-result.txt and baseline_test.go.txt.
test -s "$here/baseline-result.txt" || { echo "Missing historical baseline-result.txt" >&2; exit 1; }
test -s "$here/baseline_test.go.txt" || { echo "Missing historical baseline_test.go.txt" >&2; exit 1; }
echo "Historical characterization record preserved: docs/architecture/baseline-result.txt"

results="$(mktemp)"
trap 'rm -f "$results"' EXIT

go test -race -run '^(TestSingleLineMultiNodeRetry|TestSingleLineMidStreamNodeRepair|TestFaultIsolationScope|TestStaleScanEpochIsolation|TestConfigStoreResilienceAndHeadlessMode|TestMemoryTieredBuffering)$' -count=1 -v -timeout 45s . > "$results" 2>&1 || { cat "$results"; exit 1; }
cat "$results"
for name in TestSingleLineMultiNodeRetry TestSingleLineMidStreamNodeRepair TestFaultIsolationScope TestStaleScanEpochIsolation TestConfigStoreResilienceAndHeadlessMode TestMemoryTieredBuffering; do
  grep -q "^--- PASS: $name " "$results" || { echo "Missing target acceptance result for $name" >&2; exit 1; }
done

go test -race -count=1 ./...
go vet ./...
echo "go vet passed"

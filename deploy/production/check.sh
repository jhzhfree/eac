#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
out=${OUTPUT:-dist/production}
test "$(cat "$out/revision")" = "$(git rev-parse HEAD)"
test -s "$out/dependencies.cdx.json"
git diff --quiet HEAD -- cmd internal web/apps/console go.mod go.sum deploy/production
test "$(trivy --version | head -1)" = 'Version: 0.69.3'
govulncheck -version -db "${VULN_DB:-https://vuln.go.dev}" | grep -F 'govulncheck@v1.11.0'
govulncheck -db "${VULN_DB:-https://vuln.go.dev}" ./... >"$out/go-scan.txt"
for base in web/apps/console sdk/typescript tests/standard; do
    npm --prefix "$base" audit --audit-level=high --json >"$out/${base##*/}-audit.json"
done
trivy image --input "$out/runtime.tar" --format cyclonedx --output "$out/runtime.cdx.json"
trivy image --input "$out/runtime.tar" --scanners vuln,secret --severity HIGH,CRITICAL --exit-code 1 --format json --output "$out/runtime-scan.json"
trivy fs --scanners secret --exit-code 1 --skip-dirs .pilot --skip-dirs dist --skip-dirs node_modules --skip-dirs deploy/compose/.local --skip-files deploy/compose/.env --format json --output "$out/secret-scan.json" .
(
    cd "$out"
    sha256sum -- runtime.tar image.id revision compose.yaml runtime.example *.cdx.json THIRD_PARTY.txt *-scan.* *-audit.json >SHA256SUMS
    sha256sum -c SHA256SUMS
)

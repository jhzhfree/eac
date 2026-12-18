#!/bin/sh
# Check all preloaded infrastructure images, including providers outside the EAC archive.
set -eu
: "${IMAGE_LIST:?one image@sha256 reference per line}"
out=${OUTPUT:-dist/production}/infrastructure
mkdir -p "$out"
failed=0
count=0
while IFS= read -r ref || [ -n "$ref" ]; do
    printf '%s\n' "$ref" | grep -Eq '^[[:alnum:]_.:/-]+@sha256:[a-f0-9]{64}$' || exit 2
    digest=${ref##*@sha256:}
    docker image inspect "$ref" --format '{{.Id}}' >"$out/$digest.id"
    trivy image --image-src docker --scanners vuln,secret --format json --severity HIGH,CRITICAL \
        --exit-code 1 --output "$out/$digest.json" "$ref" </dev/null || failed=1
    count=$((count+1))
done <"$IMAGE_LIST"
test "$count" -gt 0
exit "$failed"

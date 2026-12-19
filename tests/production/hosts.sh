#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
umask 077
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT
. tests/production/network.sh
prepare_tls
test "$(go env GOVERSION)" = go1.26.12
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o "$root/bench" ./internal/pilot
chmod 555 "$root/bench"
echo "revision=$(git rev-parse HEAD)"
sha256sum "$root/bench"
python3 tests/production/lab.py "$root" "$@"

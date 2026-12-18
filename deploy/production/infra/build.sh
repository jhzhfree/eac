#!/bin/sh
# Local evaluation only. Do not publish modified third-party binaries.
set -eu
cd "$(dirname "$0")"
test "$(go env GOVERSION)" = go1.26.12
test "$(trivy --version | head -1)" = 'Version: 0.69.3'
out=${OUTPUT:-../../../dist/production/candidates}
mkdir -p "$out"
out=$(cd "$out" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mkdir "$tmp/context" "$tmp/source"
build() {
    name=$1
    docker build --network=none --target "$name" -f Containerfile --iidfile "$tmp/id" \
        -t "eac-$name:p41" "$tmp/context"
    id=$(cat "$tmp/id")
    printf '%s %s\n' "$name" "$id" >>"$tmp/images"
    docker save -o "$tmp/image.tar" "$id"
    trivy image --input "$tmp/image.tar" --format cyclonedx --output "$out/$name.cdx.json"
    trivy image --input "$tmp/image.tar" --scanners vuln,secret --severity HIGH,CRITICAL \
        --format json --output "$out/$name.json" --exit-code 1
}
build postgres
build redis
curl -fsSL https://codeload.github.com/casdoor/casdoor/tar.gz/refs/tags/v4.37.0 -o "$tmp/src.tgz"
echo "87252f1a233c757947020cab1b7e3b358924f87e1821acef3791c8f3c26e2757  $tmp/src.tgz" | sha256sum -c -
tar xzf "$tmp/src.tgz" -C "$tmp/source" --strip-components=1
patch --batch --fuzz=0 -d "$tmp/source" -p1 <casdoor.patch
(
    cd "$tmp/source"
    export GOOS=linux GOARCH=amd64 CGO_ENABLED=0 GOWORK=off
    go build -mod=readonly -trimpath -buildvcs=false \
        -ldflags="-s -w -X github.com/casdoor/casdoor/util.Version=v4.37.0-eac.1" -o "$tmp/context/server" .
    go mod verify
)
build casdoor
mv "$tmp/images" "$out/images.lock"

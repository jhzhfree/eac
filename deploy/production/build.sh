#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
test "$(go env GOVERSION)" = go1.26.12
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0
go mod verify
npm --prefix web/apps/console ci
npm --prefix web/apps/console run build
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT
for bin in eac worker; do
    go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w -buildid=" -o "$root/$bin" "./cmd/$bin"
done
cp -R web/apps/console/dist "$root/web"
chmod -R a+rX "$root/web"
out=${OUTPUT:-dist/production}
mkdir -p "$out"
docker build --network=none -f deploy/production/Containerfile -t eac-runtime:1.0.0-rc "$root"
docker image inspect eac-runtime:1.0.0-rc --format '{{.Id}}' >"$out/image.id"
docker save -o "$out/runtime.tar" eac-runtime:1.0.0-rc
git rev-parse HEAD >"$out/revision"
cp deploy/production/compose.yaml deploy/production/runtime.example "$out/"

#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
test "$(go env GOVERSION)" = go1.26.12
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0
commit=$(git rev-parse HEAD)
out=${OUTPUT:-dist/production}
mkdir -p "$out"
out=$(cd "$out" && pwd)
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT
mkdir "$root/src" "$root/image"
git archive "$commit" >"$root/src.tar"
tar xf "$root/src.tar" -C "$root/src"
cd "$root/src"
go mod download
go mod verify
npm --prefix web/apps/console ci
npm --prefix web/apps/console run build
for bin in eac worker; do
    go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w -buildid=" -o "$root/image/$bin" "./cmd/$bin"
done
cp -R web/apps/console/dist "$root/image/web"
chmod -R a+rX "$root/image/web"
GOFLAGS=-buildvcs=false OUTPUT="$out" python3 deploy/production/inventory.py
docker build --network=none -f deploy/production/Containerfile -t eac-runtime:1.0.0-rc "$root/image"
docker image inspect eac-runtime:1.0.0-rc --format '{{.Id}}' >"$out/image.id"
docker save -o "$out/runtime.tar" eac-runtime:1.0.0-rc
printf '%s\n' "$commit" >"$out/revision"
cp deploy/production/compose.yaml deploy/production/runtime.example "$out/"

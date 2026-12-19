#!/bin/sh
# Exercise the actual bearer-authenticated scrape on a disposable network.
set -eu
umask 077
dir=$(mktemp -d)
cleanup() {
    for id in ${monitor:-} ${db:-}; do docker stop -t 2 "$id" >/dev/null || true; done
    if [ -n "${net:-}" ]; then docker network rm "$net" >/dev/null; fi
    rm -f "$dir/test" "$dir/token"
    rmdir "$dir"
}
trap cleanup EXIT
CGO_ENABLED=0 GOOS=linux go test -c -o "$dir/test" ./internal/pilot
openssl rand -hex 32 >"$dir/token"
pass=$(openssl rand -hex 32)
net=$(docker network create --internal "eac-scrape-$$")
db=$(docker run -d --rm --network "$net" --network-alias database -e POSTGRES_PASSWORD="$pass" postgres:17-alpine)
image=$(awk '/image: prom\/prometheus:/{print $2}' deploy/compose/metrics.yaml)
prom() {
    docker run --rm --network "$net" --user "$(id -u):$(id -g)" \
        -v "$PWD/deploy/monitoring:/etc/prometheus:ro" -v "$dir:/run/eac/metrics:ro" "$@"
}
prom --entrypoint /bin/promtool "$image" check config /etc/prometheus/prometheus.yml
monitor=$(prom -d --network-alias monitor --tmpfs /prometheus:mode=1777 "$image")
for i in $(seq 1 30); do
    if docker exec "$db" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 1
done
docker run --rm --network "$net" --network-alias eac -v "$dir:/run/eac/metrics:ro" \
    -e EAC_TEST_DATABASE="postgres://postgres:$pass@database/postgres?sslmode=disable" -e EAC_TEST_SCRAPE=1 \
    --entrypoint /run/eac/metrics/test postgres:17-alpine -test.run '^TestPrometheusLive$' -test.v

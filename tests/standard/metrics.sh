#!/bin/sh
# Exercise the actual bearer-authenticated scrape on a disposable network.
set -eu
umask 077
dir=$(mktemp -d)
cleanup() {
    if [ -n "${probe:-}" ]; then docker rm -f "$probe" >/dev/null; fi
    if [ -n "${returning:-}" ]; then docker rm -fv "$returning" >/dev/null; fi
    for id in ${alerts:-} ${monitor:-} ${db:-}; do docker stop -t 2 "$id" >/dev/null || true; done
    if [ -n "${net:-}" ]; then docker network rm "$net" >/dev/null; fi
    rm -f "$dir/test" "$dir/token"
    rm -f "$dir/alerts/token" "$dir/alerts/url" "$dir/alerts/slack-url" "$dir/prometheus.yml" "$dir/rules.yml"
    rmdir "$dir/alerts" "$dir"
}
trap cleanup EXIT
mkdir "$dir/alerts"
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
targets=targets
if [ "${EAC_TEST_ALERT_HA:-}" = 1 ]; then targets=ha-targets; fi
prom -v "$PWD/deploy/monitoring/$targets:/etc/eac-alerts:ro" --entrypoint /bin/promtool "$image" check config /etc/prometheus/prometheus.yml
am=$(awk '/image: prom\/alertmanager:/{print $2}' deploy/compose/alerts.yaml)
openssl rand -hex 32 >"$dir/alerts/token"
echo http://eac:8080/slack >"$dir/alerts/slack-url"
echo http://eac:8080/notify >"$dir/alerts/url"
alert() {
    docker run $remove --network "$net" --user "$(id -u):$(id -g)" \
        -v "$PWD/deploy/monitoring/alertmanager-multi.yml:/etc/alertmanager/alertmanager.yml:ro" \
        -v "$dir/alerts:/run/eac/alerts:ro" "$@"
}
remove=--rm
alert --entrypoint /bin/amtool "$am" check-config /etc/alertmanager/alertmanager.yml
if [ "$targets" = ha-targets ]; then
    alerts=""
    for name in alertmanager alertmanager-b alertmanager-c; do
        set --
        for other in alertmanager alertmanager-b alertmanager-c; do
            if [ "$other" != "$name" ]; then set -- "$@" "--cluster.peer=$other:9094"; fi
        done
        if [ "$name" = alertmanager-c ] && [ "${EAC_TEST_REJOIN:-}" = 1 ]; then
            remove=""
            set -- "$@" --cluster.pushpull-interval=3s
        fi
        node=$(alert -e NO_PROXY="*" -e no_proxy="*" -d --network-alias "$name" -v /alertmanager "$am" \
            --config.file=/etc/alertmanager/alertmanager.yml --storage.path=/alertmanager \
            --cluster.listen-address=0.0.0.0:9094 "$@")
        if [ -z "$remove" ]; then returning=$node; else alerts="$alerts $node"; fi
    done
else
    alerts=$(alert -e NO_PROXY="*" -e no_proxy="*" -d --network-alias alertmanager --tmpfs /alertmanager:mode=1777 "$am" \
    --config.file=/etc/alertmanager/alertmanager.yml --storage.path=/alertmanager --cluster.listen-address=)
fi
# Accelerate evaluation only. Use the shipped routing, grouping and receiver.
sed 's/15s/1s/g' deploy/monitoring/prometheus.yml >"$dir/prometheus.yml"
sed 's/for: 1m/for: 5s/g' deploy/monitoring/rules.yml >"$dir/rules.yml"
if [ "$targets" = ha-targets ]; then
    for i in $(seq 1 40); do
        if docker exec "$db" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
        sleep 1
    done
    probe=$(docker run -d --network "$net" -v "$dir:/run/eac/metrics:ro" \
        -e EAC_TEST_DATABASE="postgres://postgres:$pass@database/postgres?sslmode=disable" -e EAC_TEST_ALERT_HA=1 -e EAC_TEST_REJOIN="${EAC_TEST_REJOIN:-}" \
        --entrypoint /run/eac/metrics/test postgres:17-alpine -test.run '^TestSilenceCluster$' -test.v)
    for i in $(seq 1 65); do
        if docker logs "$probe" 2>&1 | grep -q 'replicated silence'; then
            if [ -n "${returning:-}" ]; then
                docker stop -t 12 "$node"
            else
                docker kill "$node"
                alerts=${alerts% "$node"}
            fi
            break
        fi
        if [ "$(docker inspect -f '{{.State.Running}}' "$probe")" = false ]; then break; fi
        sleep 1
    done
    if [ -n "${returning:-}" ]; then
        for i in $(seq 1 65); do
            if docker logs "$probe" 2>&1 | grep -q 'offline changes'; then docker start "$returning"; break; fi
            if [ "$(docker inspect -f '{{.State.Running}}' "$probe")" = false ]; then break; fi
            sleep 1
        done
    fi
    status=$(docker wait "$probe")
    docker logs "$probe"
    docker rm "$probe"
    probe=""
    test "$status" = 0
fi
monitor=$(prom -d --network-alias monitor --tmpfs /prometheus:mode=1777 \
    -v "$PWD/deploy/monitoring/$targets:/etc/eac-alerts:ro" "$image" \
    --config.file=/run/eac/metrics/prometheus.yml --storage.tsdb.path=/prometheus)
for i in $(seq 1 30); do
    if docker exec "$db" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 1
done
docker run --rm --network "$net" --network-alias eac -v "$dir:/run/eac/metrics:ro" \
    -e EAC_TEST_DATABASE="postgres://postgres:$pass@database/postgres?sslmode=disable" -e EAC_TEST_SCRAPE=1 \
    --entrypoint /run/eac/metrics/test postgres:17-alpine -test.run '^TestPrometheusLive$' -test.v

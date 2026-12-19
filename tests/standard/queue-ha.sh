#!/bin/sh
# Dedicated disposable cluster, never a running deployment.
set -eu
umask 077
dir=$(mktemp -d)
project="eac-ha-$(openssl rand -hex 8)"
EAC_HA_API=$(openssl rand -hex 24)
EAC_HA_DB=$(openssl rand -hex 24)
EAC_HA_REPL=$(openssl rand -hex 24)
export EAC_HA_API EAC_HA_DB EAC_HA_REPL
compose() { docker compose -p "$project" -f deploy/ha/compose.yaml "$@"; }
cleanup() {
    if [ -n "${watcher:-}" ]; then docker rm -f "$watcher" >/dev/null; fi
    compose down -v --timeout 10
    rm -f "$dir/test"
    rmdir "$dir"
}
trap cleanup EXIT
CGO_ENABLED=0 GOOS=linux go test -c -o "$dir/test" ./internal/pilot
compose up -d queue-a
check() {
    for i in $(seq 1 100); do
        if compose exec -T "$1" curl -fs http://localhost:8008/"$2" >/dev/null 2>&1; then return; fi
        sleep 2
    done
    echo "role timeout: $1 $2" >&2
    exit 1
}
check queue-a primary
compose up -d queue-b failback
check queue-b synchronous
address() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(compose ps -q "$1")"; }
watcher=$(docker run -d --network "${project}_default" -v "$dir/test:/test:ro" \
    -e ADDRESS_a="$(address queue-a)" -e ADDRESS_b="$(address queue-b)" \
    -e EAC_TEST_ELECTION="postgres://postgres:$EAC_HA_DB@queue-a,queue-b/postgres?target_session_attrs=read-write&sslmode=disable&connect_timeout=2" \
    --entrypoint /test postgres:17-alpine -test.run '^TestQueueElection$' -test.v)
wait_for_commit() {
    for i in $(seq 1 90); do
        if docker logs "$watcher" 2>&1 | grep -q "committed $1"; then return; fi
        if [ "$(docker inspect -f '{{.State.Running}}' "$watcher")" = false ]; then break; fi
        sleep 1
    done
    docker logs "$watcher"
    exit 1
}
wait_for_commit queue-a
# Lose one DCS voter before the primary. Patroni must retain quorum.
compose kill -s SIGKILL dcs3
compose kill -s SIGKILL queue-a
wait_for_commit queue-b
compose start dcs3 queue-a
status=$(docker wait "$watcher")
docker logs "$watcher"
test "$status" = 0
check queue-a primary
check queue-b synchronous
for node in queue-a queue-b; do
    test "$(compose exec -T "$node" psql -h /tmp -Atc 'SELECT count(*) FROM eac_lease')" = 3
done
echo "PASS: synchronous replica caught up after automatic failback"

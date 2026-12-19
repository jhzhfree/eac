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
compose up -d queue-b queue-c failback
check queue-b synchronous
check queue-c synchronous
address() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(compose ps -q "$1")"; }
watcher=$(docker run -d --network "${project}_default" -v "$dir/test:/test:ro" \
    -e ADDRESS_c="$(address queue-c)" -e ADDRESS_a="$(address queue-a)" -e ADDRESS_b="$(address queue-b)" \
    -e EAC_TEST_ELECTION="postgres://postgres:$EAC_HA_DB@queue-a,queue-b,queue-c/postgres?target_session_attrs=read-write&sslmode=disable&connect_timeout=2" \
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
if [ "${EAC_TEST_PARTITION:-}" = 1 ]; then
    # Keep the postmaster and Patroni alive. Cut only this disposable
    # primary's link to peers, clients and the DCS.
    isolated=$(compose ps -q queue-a)
    docker network disconnect "${project}_default" "$isolated"
    wait_for_commit successor
    for round in 1 2 3; do
        docker exec "$isolated" sh -ec '
            if pg_isready -h /tmp -q; then
                test "$(psql -h /tmp -Atc "SELECT pg_is_in_recovery()")" = t
            fi
            test "$(curl -s -o /dev/null --max-time 5 -w "%{http_code}" localhost:8008/primary)" = 503
        '
        sleep 2
    done
    echo "PASS: majority committed while isolated leader was fenced"
    docker network connect --alias queue-a "${project}_default" "$isolated"
else
    # Lose one DCS voter before the primary. Patroni must retain quorum.
    compose kill -s SIGKILL dcs3
    compose kill -s SIGKILL queue-a
    wait_for_commit successor
    echo "PASS: new primary acknowledged the write before old primary restarted"
    compose start dcs3 queue-a
fi
status=$(docker wait "$watcher")
docker logs "$watcher"
test "$status" = 0
check queue-a primary
check queue-b synchronous
check queue-c synchronous
for node in queue-a queue-b queue-c; do
    test "$(compose exec -T "$node" psql -h /tmp -Atc 'SELECT count(*) FROM eac_lease')" = 3
done
echo "PASS: synchronous replica caught up after automatic failback"

if [ "${EAC_TEST_PARTITION:-}" = 1 ]; then exit 0; fi

# Stop both followers and verify a lone primary cannot confirm the write.
compose kill -s SIGKILL queue-b queue-c
compose exec -T queue-a psql -h /tmp -v ON_ERROR_STOP=1 -c "UPDATE eac_lease SET attempts=attempts+1" &
writer=$!
waiting() {
    compose exec -T queue-a psql -h /tmp -Atc "SELECT count(*) FROM pg_stat_activity WHERE wait_event='SyncRep' AND query LIKE 'UPDATE eac_lease%'"
}
for i in $(seq 1 30); do
    if [ "$(waiting)" -ge 1 ]; then break; fi
    sleep 1
done
test "$(waiting)" -ge 1
sleep 8
test "$(waiting)" -ge 1
echo "PASS: lone primary waiting for synchronous replica"
compose start queue-b queue-c
check queue-b synchronous
check queue-c synchronous
wait "$writer"
# Lose DCS majority. Verify demotion from the database itself, not just REST.
compose kill -s SIGKILL dcs2 dcs3
sleep 30
for round in 1 2 3; do
    for node in queue-a queue-b queue-c; do
        compose exec -T "$node" sh -ec '
            if pg_isready -h /tmp -q; then
                test "$(psql -h /tmp -Atc "SELECT pg_is_in_recovery()")" = t
            fi
            test "$(curl -s -o /dev/null --max-time 5 -w "%{http_code}" localhost:8008/primary)" = 503
        '
    done
    sleep 2
done
echo "PASS: no writable leader after loss of DCS majority"

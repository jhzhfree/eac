#!/bin/sh
# Linux amd64. All services live on a disposable internal network.
set -eu
cd "$(dirname "$0")/../.."
test "$(go env GOVERSION)" = go1.26.12
lock=${OUTPUT:-dist/production}/candidates/images.lock
image(){
    awk -v name="$1" '$1==name {print $2}' "$lock" | grep -Ex 'sha256:[0-9a-f]{64}'
}
pg=$(image postgres)
cache=$(image redis)
runner=golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe
root=$(mktemp -d)
id=eac-load-$(openssl rand -hex 6)
network=${EAC_NETWORK_BENCH:-0}
if [ "$network" = 1 ]; then . tests/production/network.sh; fi
cleanup(){
    if [ "$network" = 1 ]; then
        docker stop -t 2 "$id-gw0" "$id-gw1" "$id-gw2" "$id-mock" >/dev/null 2>&1 || true
    fi
    docker stop -t 8 "$id-load" "$id-cache" "$id-db" >/dev/null 2>&1 || true
    # Auto-removal can still hold volume references after docker stop returns.
    for kind in volume network; do
        for attempt in $(seq 1 15); do
            docker "$kind" inspect "$id" >/dev/null 2>&1 || break
            docker "$kind" rm "$id" >/dev/null 2>&1 && break
            sleep 1
        done
        if docker "$kind" inspect "$id" >/dev/null 2>&1; then
            echo "Cleanup pending: $kind $id" >&2
        fi
    done
    rm -rf -- "$root"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o "$root/bench" ./internal/pilot
chmod 555 "$root/bench"
if [ "$network" = 1 ]; then prepare_nodes; prepare_tls; fi
docker network create --internal "$id" >/dev/null
docker volume create "$id" >/dev/null
data="$id:/var/lib/postgresql/data"
docker run --rm --network none -v "$data" --entrypoint initdb "$pg" \
    -U postgres --locale=C -E UTF8 --auth-local=trust --auth-host=scram-sha-256
set -- "$pg"
if [ "$network" = 1 ]; then
    set -- -v "$root/pin:/pin:ro" --entrypoint /pin "$pg" "$services" /usr/local/bin/postgres
fi
case "${EAC_DB_PROFILE:-default}" in
    default) ;;
    steady)
        # Spread dirty page writes over a larger budget without relaxing durability.
        set -- "$@" -c shared_buffers=512MB -c max_wal_size=4GB -c checkpoint_timeout=15min \
            -c checkpoint_completion_target=0.95 -c log_checkpoints=on ;;
    *) echo 'unknown database profile' >&2; exit 2 ;;
esac
docker run -d --rm --network "$id" --network-alias db --name "$id-db" -v "$data" "$@" \
    -c 'listen_addresses=*' -c track_wal_io_timing=on >/dev/null
for i in $(seq 1 30); do
    if docker exec "$id-db" pg_isready -U postgres >/dev/null; then break; fi
    sleep 1
done
sql(){ docker exec -i "$id-db" psql -X -U postgres -v ON_ERROR_STOP=1 "$@"; }
sql -Atc "SELECT name||'='||current_setting(name) FROM pg_settings WHERE name IN
 ('checkpoint_timeout','checkpoint_completion_target','max_wal_size','shared_buffers','fsync','synchronous_commit')
 ORDER BY name"
password=$(openssl rand -hex 24)
printf "ALTER ROLE postgres PASSWORD '%s';\n" "$password" | sql
docker exec "$id-db" /bin/sh -c 'echo "host all all samenet scram-sha-256" >> "$PGDATA/pg_hba.conf"'
sql -c "SELECT pg_reload_conf()"
set -- "$cache"
if [ "$network" = 1 ]; then
    set -- -v "$root/pin:/pin:ro" --entrypoint /pin "$cache" "$services" /usr/local/bin/redis-server
fi
docker run -d --rm --network "$id" --network-alias cache --name "$id-cache" "$@" --protected-mode no >/dev/null
pool=${EAC_POOL_SIZE:-4}
case "$pool" in [1-9]|1[0-9]|2[0-4]) ;; *) echo 'invalid pool size' >&2; exit 2 ;; esac
export EAC_TEST_DATABASE="postgres://postgres:$password@db/postgres?sslmode=disable&pool_max_conns=$pool"
export EAC_TEST_REDIS=cache:6379
export EAC_WARM_SECONDS=${EAC_WARM_SECONDS:-300} EAC_RUN_SECONDS=${EAC_RUN_SECONDS:-1800} EAC_RPS=${EAC_RPS:-300}
printf 'revision=%s pg=%s cache=%s rps=%s warm=%s steady=%s\n' "$(git rev-parse HEAD)" "$pg" "$cache" "$EAC_RPS" "$EAC_WARM_SECONDS" "$EAC_RUN_SECONDS"
printf 'pool=%s catchup=%s\n' "$pool" "${EAC_CATCHUP_RPS:-raw}"
set -- "$runner" /bench
if [ "$network" = 1 ]; then
    start_nodes
    set -- -e EAC_NETWORK_BENCH=1 -e EAC_BENCH_SCHEMA -v "$root/load:/tls:ro" -v "$root/pin:/pin:ro" "$runner" /pin "$driver" /bench
fi
echo "rolling_pace=${EAC_PACE:-0}"
rc=0
docker run --rm --network "$id" --name "$id-load" -v "$root/bench:/bench:ro" \
    -e EAC_TEST_DATABASE -e EAC_TEST_REDIS -e EAC_CAPACITY=1 -e EAC_WARM_SECONDS -e EAC_RUN_SECONDS \
    -e EAC_RPS -e EAC_CATCHUP_RPS -e EAC_PACE -e EAC_SPILLOVER -e GOMAXPROCS=1 -e GOGC=200 "$@" -test.timeout=130m -test.v \
    -test.run '^(TestReplicaTraffic|TestSnapshotQueue)$' || rc=$?
sql -c "SELECT wal_write,wal_sync,wal_write_time,wal_sync_time FROM pg_stat_wal"
sql -c "SELECT num_timed,num_requested,write_time,sync_time,buffers_written FROM pg_stat_checkpointer"
exit "$rc"

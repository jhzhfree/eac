#!/bin/sh
# Disposable OpenBao and PostgreSQL fixtures. No published ports or persistent volumes.
set -eu
umask 077
dir=$(mktemp -d)
cleanup() {
    for id in ${watcher:-} ${primary:-} ${standby:-} ${bao:-} ${pg:-}; do docker stop -t 2 "$id" >/dev/null || true; done
    if [ -n "${net:-}" ]; then docker network rm "$net" >/dev/null || true; fi
    rm -f "$dir/test" "$dir/ca" "$dir/token" "$dir/queue.key" "$dir/leases/"*/*.lease
    if [ -d "$dir/leases" ]; then rmdir "$dir/leases/first" "$dir/leases/second" "$dir/leases"; fi
    rmdir "$dir"
}
trap cleanup EXIT
CGO_ENABLED=0 GOOS=linux go test -c -o "$dir/test" ./internal/pilot
net=$(docker network create --internal "eac-bao-$$")
pass=$(openssl rand -hex 32)
openssl rand -hex 32 >"$dir/token"
pg=$(docker run -d --rm --network "$net" --network-alias database -e POSTGRES_PASSWORD="$pass" postgres:17-alpine)
bao=$(docker run -d --rm --network "$net" -e BAO_DEV_ROOT_TOKEN_ID="$(cat "$dir/token")" \
    openbao/openbao:2.4.4@sha256:595c83b42614a4d2b044608e4593c05b019c5db25bc9c185d8fff3ac96c03ddd \
    server -dev -dev-tls -dev-tls-cert-dir=/tmp -dev-listen-address=0.0.0.0:8200)
cli() {
    docker exec -i -e BAO_TOKEN="$(cat "$dir/token")" -e BAO_ADDR=https://127.0.0.1:8200 \
        -e BAO_CACERT=/tmp/vault-ca.pem "$bao" bao "$@"
}
for i in $(seq 1 45); do
    if cli status >/dev/null 2>&1 && docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 1
done
docker exec "$bao" cat /tmp/vault-ca.pem >"$dir/ca"
cli secrets enable database
cli write sys/policies/password/long policy=- <<'POLICY'
length = 40
rule "charset" {
 charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
 min-chars = 1
}
POLICY
cli write database/config/postgres plugin_name=postgresql-database-plugin allowed_roles=reader \
    connection_url='postgresql://{{username}}:{{password}}@database:5432/postgres?sslmode=disable' \
    username=postgres password="$pass" password_policy=long
cli write database/roles/reader db_name=postgres default_ttl=2m max_ttl=5m \
    creation_statements="CREATE ROLE \"{{name}}\" WITH LOGIN PASSWORD '{{password}}' VALID UNTIL '{{expiration}}';"
for i in 1 2; do
    cli kv put secret/test/local/assets/service system=assets name=service project=ops auth=bearer \
        environment=test zone=local endpoint=https://assets.example secret="$(openssl rand -hex 32)" >/dev/null
done
mkdir -p "$dir/leases/first" "$dir/leases/second"
openssl rand -hex 32 >"$dir/queue.key"
run_fixture() {
docker run --rm --network "$net" -v "$dir:/fixture:ro" -v "$dir/leases:/fixture/leases:rw" -e EAC_TEST_BAO_PHASE="$1" -e SSL_CERT_FILE=/fixture/ca \
    -e EAC_TEST_BAO_HOST="$(docker inspect -f '{{.Config.Hostname}}' "$bao")" \
    -e EAC_TEST_BAO_CIDR="$(docker network inspect -f '{{(index .IPAM.Config 0).Subnet}}' "$net")" \
    --entrypoint /fixture/test postgres:17-alpine -test.run '^TestBaoLive$' -test.v
}
count_roles() {
    docker exec "$pg" psql -U postgres -Atc "SELECT count(*) FROM pg_roles WHERE rolcanlogin AND rolname <> 'postgres'"
}
run_fixture ""
test "$(count_roles)" = 0
status=0
run_fixture crash || status=$?
test "$status" = 42
test "$(count_roles)" = 1
run_fixture restart
test "$(count_roles)" = 0
echo "PASS: temporary PostgreSQL login count 0 -> 1 -> 0 across process exit and restart"

status=0
run_fixture crash || status=$?
test "$status" = 42
test "$(count_roles)" = 1
run_fixture takeover
test "$(count_roles)" = 0
echo "PASS: second replica revoked first replica's lease"

# Simulate loss of the provider response before any replica could journal it.
cli read database/creds/reader >/dev/null
test "$(count_roles)" = 1
run_fixture inventory
test "$(count_roles)" = 0
echo "PASS: unjournaled lease reconciled from dedicated role inventory"

# Replicate the queue independently from the business database.
primary=$(docker run -d --rm --network "$net" --network-alias writer -e POSTGRES_PASSWORD="$pass" postgres:17-alpine)
for i in $(seq 1 45); do
    if docker exec "$primary" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then break; fi
    sleep 1
done
docker exec "$primary" sh -c 'echo "host replication postgres all scram-sha-256" >> "$PGDATA/pg_hba.conf"'
docker exec "$primary" psql -U postgres -c 'SELECT pg_reload_conf()'
standby=$(docker run -d --rm --network "$net" --network-alias follower -u postgres -e PGPASSWORD="$pass" --entrypoint sh postgres:17-alpine -ec '
    pg_basebackup -h writer -U postgres -D /tmp/replica -R -X stream
    exec postgres -D /tmp/replica')
sql() { docker exec "$1" psql -U postgres -At -v ON_ERROR_STOP=1 -c "$2"; }
for i in $(seq 1 45); do
    if [ "$(sql "$primary" "SELECT count(*) FROM pg_stat_replication WHERE state='streaming'")" = 1 ]; then break; fi
    sleep 1
done
replica_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$standby")
test "$(sql "$standby" 'SELECT pg_is_in_recovery()')" = t
# No writable fixture volume is shared by these two clients.
run_database_fixture() {
    docker run "$2" --network "$net" -v "$dir:/fixture:ro" -e EAC_TEST_PROMOTED="$replica_ip" -e EAC_TEST_BAO_PHASE="$1" -e SSL_CERT_FILE=/fixture/ca \
        -e EAC_TEST_DATABASE="postgres://postgres:$pass@writer,follower/postgres?sslmode=disable&target_session_attrs=read-write&connect_timeout=2" \
        -e EAC_TEST_BAO_HOST="$(docker inspect -f '{{.Config.Hostname}}' "$bao")" \
        -e EAC_TEST_BAO_CIDR="$(docker network inspect -f '{{(index .IPAM.Config 0).Subnet}}' "$net")" \
        --entrypoint /fixture/test postgres:17-alpine -test.run '^TestBaoLive$' -test.v
}
status=0
run_database_fixture dbcrash --rm || status=$?
test "$status" = 42
test "$(count_roles)" = 1
watcher=$(run_database_fixture dbrecover -d)
for i in $(seq 1 30); do
    if docker logs "$watcher" 2>&1 | grep -q 'watcher connected'; then break; fi
    sleep 1
done
docker logs "$watcher" 2>&1 | grep 'watcher connected'
lsn=$(sql "$primary" 'SELECT pg_current_wal_flush_lsn()')
for i in $(seq 1 15); do
    if [ "$(sql "$standby" "SELECT pg_last_wal_replay_lsn()>='$lsn'::pg_lsn")" = t ]; then break; fi
    sleep 1
done
test "$(sql "$standby" 'SELECT count(*) FROM eac_lease WHERE due>now()')" = 1
docker stop -t 3 "$primary" >/dev/null
primary=
test "$(sql "$standby" 'SELECT pg_promote(true,20)')" = t
status=$(docker wait "$watcher")
docker logs "$watcher"
docker rm "$watcher" >/dev/null
watcher=
test "$status" = 0
test "$(count_roles)" = 0
echo "PASS: database-backed takeover without a shared queue volume"

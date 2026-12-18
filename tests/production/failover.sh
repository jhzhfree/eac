#!/bin/sh
# A fenced PostgreSQL 17 drill on an ephemeral internal network, with no published ports.
set -eu
image=postgres:17-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325
net=eac-ha-$(openssl rand -hex 6)
primary=$net-a
standby=$net-b
cleanup() {
    docker stop -t 15 "$standby" "$primary" >/dev/null 2>&1 || true
    docker network rm "$net" >/dev/null
}
docker network create --internal "$net" >/dev/null
trap cleanup EXIT
docker run --rm -d --name "$primary" --network "$net" -e POSTGRES_HOST_AUTH_METHOD=trust "$image" \
    postgres -c wal_level=replica -c max_wal_senders=4 -c archive_mode=on \
    -c 'archive_command=test ! -f /tmp/%f && cp %p /tmp/%f' >/dev/null
query() { docker exec "$1" psql -XqAt -U postgres -v ON_ERROR_STOP=1 -c "$2"; }
wait_db() {
    for attempt in $(seq 1 60); do
        if docker exec "$1" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then return; fi
        sleep 1
    done
    exit 1
}
wait_db "$primary"
docker exec "$primary" sh -ec 'echo "host replication postgres all trust" >> "$PGDATA/pg_hba.conf"'
query "$primary" "SELECT pg_reload_conf(); CREATE TABLE revoked(id text PRIMARY KEY)"
docker run --rm -d --name "$standby" --network "$net" --user postgres -e SOURCE="$primary" \
    --entrypoint sh "$image" -ec '
    pg_basebackup -h "$SOURCE" -U postgres -D "$PGDATA/replica" -R -X stream
    pg_verifybackup "$PGDATA/replica"
    exec postgres -D "$PGDATA/replica"
    ' >/dev/null
wait_db "$standby"
test "$(query "$standby" 'SELECT pg_is_in_recovery()')" = t
query "$primary" "ALTER SYSTEM SET synchronous_standby_names='*'"
query "$primary" "SELECT pg_reload_conf()"
query "$primary" "SET statement_timeout='10s'; SET synchronous_commit='remote_apply'; INSERT INTO revoked VALUES ('agent')"
test "$(query "$standby" 'SELECT count(*) FROM revoked')" = 1
query "$primary" "SELECT pg_switch_wal()"
for i in $(seq 1 15); do
    if [ "$(query "$primary" 'SELECT archived_count>0 FROM pg_stat_archiver')" = t ]; then break; fi
    sleep 1
done
test "$(query "$primary" 'SELECT archived_count>0 FROM pg_stat_archiver')" = t
docker stop -t 15 "$primary" >/dev/null
test "$(query "$standby" 'SELECT pg_promote(true,30)')" = t
test "$(query "$standby" "SELECT count(*) FROM revoked WHERE id='agent'")" = 1
query "$standby" "INSERT INTO revoked VALUES ('after')"
test "$(query "$standby" 'SELECT count(*) FROM revoked')" = 2
echo "PASS verified physical backup, WAL archive, synchronous replication, fenced promotion and revocation watermark"

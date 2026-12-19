#!/bin/sh
# Only a disposable isolated PostgreSQL instance is supported.
set -eu
cd "$(dirname "$0")/../.."
: "${P4_CONTAINER:?set disposable PostgreSQL container}"
if [ -z "${P4_TARGET:-}" ]; then : "${P4_PORT:?set isolated loopback port}"; fi
source_db=$P4_CONTAINER
source_identity=${P4_IDENTITY_CONTAINER:-$source_db}
umask 077
suffix=$(openssl rand -hex 6)
dir=$(mktemp -d)
trap 'rm -rf -- "$dir"' EXIT
export EAC_DB=business_$suffix IDENTITY_DB=identity_$suffix DEPLOYMENT=fixture KEY_VERSION=one
export SIGNING_KEY=$dir/sign VERIFY_KEY=$dir/verify CONFIG_BUNDLE=$dir/config
export CONTROL_PASSPHRASE=$dir/control IDENTITY_PASSPHRASE=$dir/identity CONFIG_PASSPHRASE=$dir/configkey EVENTS_PASSPHRASE=$dir/archive
for file in control identity configkey archive config; do openssl rand -hex 32 >"$dir/$file"; done
openssl genpkey -algorithm ED25519 -out "$SIGNING_KEY"
openssl pkey -in "$SIGNING_KEY" -pubout -out "$VERIFY_KEY"
on_db() { docker exec -i "$1" psql -XqAt -v ON_ERROR_STOP=1 -U postgres -d "$2"; }
psql_db() {
 case "$1" in
  "$IDENTITY_DB") server=${P4_IDENTITY_CONTAINER:-$P4_CONTAINER} ;;
  "tickets_$suffix") server=$source_db ;;
  *) server=$P4_CONTAINER ;;
 esac
 on_db "$server" "$1"
}
sql() { psql_db "$EAC_DB"; }
expect_failure() { if "$@" >"$dir/unexpected" 2>&1; then echo "expected denial"; exit 1; fi; }
vault() { python3 deploy/production/vault.py "$@"; }
echo "CREATE DATABASE $EAC_DB; CREATE DATABASE tickets_$suffix;" | on_db "$source_db" postgres
echo "CREATE DATABASE $IDENTITY_DB" | on_db "$source_identity" postgres
echo "CREATE DATABASE restore_$EAC_DB" | on_db "${P4_TARGET:-$source_db}" postgres
echo "CREATE DATABASE restore_$IDENTITY_DB" | on_db "${P4_IDENTITY_TARGET:-$source_identity}" postgres
if [ -n "${P4_TARGET:-}" ]; then
 docker exec -e ENVIRONMENT=test -e DB="$EAC_DB" "$source_db" sh -ec '
  export PGPASSWORD="$POSTGRES_PASSWORD" DATABASE_URL="postgres://postgres@127.0.0.1/$DB?sslmode=disable"
  /tmp/eac migrate'
else
 DATABASE_URL="postgres://postgres@127.0.0.1:$P4_PORT/$EAC_DB?sslmode=disable" ENVIRONMENT=test .pilot/eac4 migrate
fi
sql <deploy/production/roles.sql
if [ -n "${CASDOOR_SCHEMA_CONTAINER:-}" ]; then
 docker exec "$CASDOOR_SCHEMA_CONTAINER" pg_dump --schema-only --no-owner --no-acl -U casdoor -d casdoor >"$dir/identity.sql"
 psql_db "$IDENTITY_DB" <"$dir/identity.sql" >/dev/null
fi
echo "CREATE TABLE identity_fixture(id text primary key,disabled boolean default false); INSERT INTO identity_fixture VALUES('demo',false);" | psql_db "$IDENTITY_DB"
sql <<'SQL'
UPDATE control SET data='{"Version":10,"Blocked":{},"Devices":{"agent":{"Client":"machine","Subject":"sub","Credential":{"KeyHash":"old"}}},"Grants":{"grant":{"Account":"desk","Status":"approved"}},"Active":{"svc/write":"rev"},"Releases":{"rev":{"Operation":"submit"}}}';
INSERT INTO calls(id,instance,grant_id,revision,status) VALUES('req','agent','grant','rev','DISPATCHING'),('queue','agent','grant','rev','QUEUED');
INSERT INTO events(actor,action,target,at,detail) VALUES('audit','hold','x',now()-interval '190 days','{}'),('audit','expired','y',now()-interval '190 days','{}');
INSERT INTO eac_legal_hold VALUES(1,'hold-1');
SET ROLE eac_runtime;
INSERT INTO events(actor,action,target,detail) VALUES('app','test','a','{}');
SQL
for stmt in "DELETE FROM events" "UPDATE events SET actor='bad'" "TRUNCATE events" "UPDATE eac_guard SET ready=true" "INSERT INTO events(seq) VALUES(11)"; do
 echo "SET ROLE eac_runtime; $stmt" | expect_failure sql
done
echo "SET ROLE eac_archive; INSERT INTO events(actor) VALUES('bad')" | expect_failure sql
echo "PASS append-only grants"
vault archive "$dir/audit"
vault verify-archive "$dir/audit"
vault prune "$dir/audit"
test "$(echo "SELECT count(*) FROM events WHERE action='expired' OR action='hold'" | sql)" = 1
test "$(echo "SELECT action FROM events WHERE seq=1" | sql)" = hold
echo "PASS independent archive, restore to staging and legal hold"
python3 -B tests/production/barrier.py
vault backup "$dir/checkpoint"
vault verify-backup "$dir/checkpoint"
echo "UPDATE control SET data=jsonb_set(data,'{Blocked,device/agent}','true');" | sql
echo "CREATE TABLE receipts(request_id text PRIMARY KEY,account text,ticket_id bigint,project text,requester text);INSERT INTO receipts VALUES('req','desk',42,'it','agent');" | psql_db "tickets_$suffix"
echo "UPDATE identity_fixture SET disabled=true WHERE id='demo'" | psql_db "$IDENTITY_DB"
echo "COPY (SELECT id FROM identity_fixture WHERE disabled) TO STDOUT" | psql_db "$IDENTITY_DB" >"$dir/disabled"
export P4_CONTAINER=${P4_TARGET:-$source_db} P4_IDENTITY_CONTAINER=${P4_IDENTITY_TARGET:-$source_identity}
export EAC_DB=restore_$EAC_DB IDENTITY_DB=restore_$IDENTITY_DB
(
 export EAC_DB=partial_$suffix IDENTITY_DB=other_$suffix
 echo "CREATE DATABASE $EAC_DB" | on_db "$P4_CONTAINER" postgres
 echo "CREATE DATABASE $IDENTITY_DB" | on_db "$P4_IDENTITY_CONTAINER" postgres
 # Inject a late config extraction failure after the SQL restores commit.
 expect_failure vault restore "$dir/checkpoint" --config-out "$dir/missing/config"
 test "$(echo "SELECT NOT ready FROM eac_guard" | sql)" = t
 expect_failure sql <deploy/production/activate.sql
 grep -q 'incomplete paired restore' "$dir/unexpected"
 echo "PASS interrupted paired restore cannot activate"
)
start=$(date +%s)
incident=$(python3 -c 'from datetime import datetime,timezone;print(datetime.now(timezone.utc).isoformat())')
expect_failure vault restore "$dir/checkpoint" --config-out "$dir/restored" --incident-at 2000-01-01T00:00:00Z
( export IDENTITY_PASSPHRASE=$dir/archive; expect_failure vault restore "$dir/checkpoint" --config-out "$dir/restored" )
test "$(echo "SELECT to_regclass('public.control') IS NULL" | sql)" = t
echo "PASS invalid incident and wrong identity key rejected before business restore"
vault restore "$dir/checkpoint" --config-out "$dir/restored" --incident-at "$incident"
cmp "$dir/config" "$dir/restored"
test "$(echo 'SELECT id FROM identity_fixture' | psql_db "$IDENTITY_DB")" = demo
test "$(echo "SELECT NOT ready FROM eac_guard" | sql)" = t
test "$(echo "SELECT disabled FROM identity_fixture WHERE id='demo'" | psql_db "$IDENTITY_DB")" = f
{
 echo "CREATE TEMP TABLE disabled(id text PRIMARY KEY); COPY disabled FROM STDIN;"
 cat "$dir/disabled"
 echo '\.'
 echo "UPDATE identity_fixture SET disabled=true WHERE id IN (SELECT id FROM disabled);"
} | psql_db "$IDENTITY_DB"
test "$(echo "SELECT disabled FROM identity_fixture WHERE id='demo'" | psql_db "$IDENTITY_DB")" = t
sql <deploy/production/roles.sql
test "$(echo "SELECT data->'Blocked'->>'device/agent'='true' AND data->'Devices'->'agent'->'Credential'='{}' AND data->'Grants'->'grant'->>'Status'='revoked' AND data->'Active'='{}' FROM control" | sql)" = t
test "$(echo "SELECT status FROM calls WHERE id='queue'" | sql)" = CANCELLED
expect_failure sql <deploy/production/activate.sql
{
 echo "CREATE TEMP TABLE evidence(request_id text, account text,ticket_id bigint,project text,requester text,PRIMARY KEY(request_id,account));"
 echo "SET eac.verified_project='it'; SET eac.verified_account='desk';"
 echo "COPY evidence FROM STDIN;"
 echo "COPY receipts TO STDOUT" | psql_db "tickets_$suffix"
 echo '\.'
 cat deploy/production/receipts.sql
} | sql
test "$(echo "SELECT receipt FROM calls WHERE id='req' AND status='SUCCESS'" | sql)" = 42
sql <deploy/production/activate.sql
test "$(echo "SELECT count(*) FROM receipts" | psql_db "tickets_$suffix")" = 1
test "$(( $(date +%s) - start ))" -le 7200
echo "PASS dual restore, revocation quarantine, single receipt, gate opened after $(( $(date +%s) - start ))s"
printf x >>"$dir/checkpoint/control"
expect_failure vault verify-backup "$dir/checkpoint"
echo "PASS altered backup rejected"

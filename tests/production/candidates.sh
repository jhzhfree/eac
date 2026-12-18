#!/bin/sh
# Only synthetic data on a fresh internal network. No host ports.
set -eu
cd "$(dirname "$0")/../.."
lock=${OUTPUT:-dist/production}/candidates/images.lock
image(){
    ref=$(awk -v name="$1" '$1==name {print $2}' "$lock")
    printf '%s\n' "$ref" | grep -Ex 'sha256:[0-9a-f]{64}'
}
pg=$(image postgres)
cache=$(image redis)
idp=$(image casdoor)
root=$(mktemp -d)
id=eac-candidate-$(openssl rand -hex 6)
cleanup(){
    docker stop -t 6 "$id-idp" "$id-db" "$id-cache" >/dev/null 2>&1 || true
    docker volume rm "$id" >/dev/null 2>&1 || true
    docker network rm "$id" >/dev/null 2>&1 || true
    rm -rf -- "$root"
}
trap cleanup EXIT
cp deploy/compose/init.py "$root"
python3 "$root/init.py"
. "$root/.env"
export PROBE_SECRET
cat >"$root/app.conf" <<'CONF'
appname = casdoor
httpport = 8000
runmode = prod
copyrequestbody = true
verificationCodeTimeout = 10
initScore = 0
authState = "casdoor"
batchSize = 100
quota = {"organization": -1, "user": -1, "application": -1, "provider": -1}
initDataFile = "./init_data.json"
CONF
chmod 644 "$root/app.conf"
CGO_ENABLED=0 go test -c -tags integration -o "$root/probe" ./tests/integration
docker network create --internal "$id" >/dev/null
docker volume create "$id" >/dev/null
docker run -d --rm --network "$id" --name "$id-cache" "$cache" >/dev/null
docker exec "$id-cache" /usr/local/bin/redis-cli ping | grep -x PONG
data="$id:/var/lib/postgresql/data"
docker run --rm --network none -v "$data" --entrypoint initdb "$pg" -U postgres --locale=C -E UTF8 --auth-local=trust --auth-host=scram-sha-256
docker run -d --rm --network "$id" --network-alias db --name "$id-db" -v "$data" "$pg" -c 'listen_addresses=*' >/dev/null
for i in $(seq 1 30); do
    if docker exec "$id-db" pg_isready -U postgres >/dev/null; then break; fi
    sleep 1
done
docker exec "$id-db" /bin/sh -c 'echo "host all all samenet scram-sha-256" >> "$PGDATA/pg_hba.conf"'
docker exec "$id-db" psql -U postgres -c 'select pg_reload_conf()'
docker exec "$id-db" createuser -U postgres casdoor
docker exec "$id-db" createdb -U postgres -O casdoor casdoor
printf "ALTER ROLE casdoor PASSWORD '%s';\n" "$IDP_PASSWORD" | docker exec -i "$id-db" psql -v ON_ERROR_STOP=1 -U postgres
docker run -d --rm --network "$id" --network-alias casdoor --name "$id-idp" \
    -v "$root/.local/init_data.json:/init_data.json:ro" -v "$root/app.conf:/conf/app.conf:ro" \
    -e driverName=postgres -e "dataSourceName=host=db port=5432 user=casdoor password=$IDP_PASSWORD dbname=casdoor sslmode=disable" \
    -e dbName=casdoor -e origin=http://127.0.0.1:19000 -e initAdminPassword="$ADMIN_PASSWORD" \
    -e initDataNewOnly=true -e showSql=false "$idp" >/dev/null
for i in $(seq 1 60); do
    docker inspect "$id-idp" >/dev/null
    if docker exec "$id-db" psql -U postgres -d casdoor -Atc "select count(*) from application where name='eac-probe'" 2>/dev/null | grep -qx 1; then break; fi
    sleep 1
done
docker run --rm --network "$id" -v "$root/probe:/probe:ro" -e PROBE_SECRET --entrypoint /probe "$cache" -test.v

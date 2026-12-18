#!/bin/sh
# Local TLS-only fixture. Each dependency is reachable solely over the test network.
set -eu
cd "$(dirname "$0")/../.."
umask 077
root=$(mktemp -d)
id=eac-live-$(openssl rand -hex 5)
export EAC_IMAGE=eac-runtime:1.0.0-rc TLS_DIR=$root/tls RUNTIME_ENV=$root/runtime MIGRATION_ENV=$root/owner
export PORT_RANGE=19441-19443
compose(){ docker compose -p "$id" -f deploy/production/compose.yaml -f "$root/test.yaml" "$@"; }
cleanup(){
    compose down --timeout 10 >/dev/null 2>&1 || true
    docker stop -t 8 "$id-db" "$id-redis" "$id-idp" >/dev/null 2>&1 || true
    docker network rm "$id" >/dev/null
    rm -rf -- "$root"
}
mkdir -m 755 "$TLS_DIR"
openssl req -newkey rsa:2048 -nodes -x509 -days 1 -keyout "$TLS_DIR/server.key" -out "$TLS_DIR/server.crt" \
    -subj /CN=db -addext "subjectAltName=DNS:db,DNS:cache,DNS:issuer,IP:127.0.0.1" 2>/dev/null
cp "$TLS_DIR/server.crt" "$TLS_DIR/roots.pem"
chmod 444 "$TLS_DIR"/*
cat >"$root/test.yaml" <<EOF
networks:
  default:
    name: $id
    external: true
EOF
cache=$(openssl rand -hex 24)
cat >"$RUNTIME_ENV" <<EOF
DATABASE_URL=postgres://runtime@db:5432/postgres?sslmode=verify-full&sslrootcert=/tls/roots.pem&target_session_attrs=read-write
CACHE_ADDR=cache:6379
CACHE_PASSWORD=$cache
STORAGE_KEY=$(openssl rand -hex 32)
WEB_SECRET=$(openssl rand -hex 32)
ORIGIN=https://127.0.0.1:19441
ISSUER=https://issuer
IDP_INTERNAL=https://issuer
AUDIENCE=https://gateway/runtime
USER_ROLES={}
BACKEND=https://issuer
NETWORK=192.0.2.0/24
ZONE=local
ENABLE_WRITES=no
ACCOUNTS={}
EOF
sed 's|://runtime@|://postgres@|' "$RUNTIME_ENV" >"$MIGRATION_ENV"
docker network create "$id" >/dev/null
trap cleanup EXIT
docker run -d --rm --network "$id" --network-alias db --name "$id-db" -v "$TLS_DIR:/tls:ro" \
    -e POSTGRES_HOST_AUTH_METHOD=trust --entrypoint sh \
    postgres:17-alpine@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325 \
    -ec 'cp /tls/server.key /tmp/key; chmod 600 /tmp/key; chown postgres /tmp/key; exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/tls/server.crt -c ssl_key_file=/tmp/key' >/dev/null
docker run -d --rm --network "$id" --network-alias cache --name "$id-redis" -v "$TLS_DIR:/tls:ro" \
    redis:7.4-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe \
    redis-server --port 0 --tls-port 6379 --tls-cert-file /tls/server.crt --tls-key-file /tls/server.key \
    --tls-ca-cert-file /tls/roots.pem --tls-auth-clients no --requirepass "$cache" >/dev/null
modulus=$(openssl rsa -in "$TLS_DIR/server.key" -noout -modulus | python3 -c 'import sys,base64;print(base64.urlsafe_b64encode(bytes.fromhex(sys.stdin.read().split("=")[1])).decode().rstrip("="))')
cat >"$root/issuer.conf" <<EOF
server {
 listen 443 ssl;
 ssl_certificate /tls/server.crt;
 ssl_certificate_key /tls/server.key;
 location = /.well-known/jwks { default_type application/json; return 200 '{"keys":[{"kty":"RSA","n":"$modulus","e":"AQAB"}]}'; }
}
EOF
docker run -d --rm --network "$id" --network-alias issuer --name "$id-idp" -v "$TLS_DIR:/tls:ro" \
    -v "$root/issuer.conf:/etc/nginx/conf.d/default.conf:ro" nginx:1.28-alpine@sha256:a8b39bd9cf0f83869a2162827a0caf6137ddf759d50a171451b335cecc87d236 >/dev/null
sql(){ docker exec -i "$id-db" psql -XqAt -v ON_ERROR_STOP=1 -U postgres; }
compose run --rm --no-deps -T migrate
sql <deploy/production/roles.sql
echo 'CREATE ROLE runtime LOGIN IN ROLE eac_runtime;' | sql
sql <deploy/production/activate.sql
compose up -d gateway
status(){ curl -s --max-time 5 --cacert "$TLS_DIR/roots.pem" -o /dev/null -w '%{http_code}' "https://127.0.0.1:$1/$2"; }
for port in 19441 19442 19443; do
    for attempt in $(seq 1 40); do
        if [ "$(status "$port" readyz)" = 200 ];then break;fi
        sleep 1
    done
    test "$(status "$port" readyz)" = 200 || { compose logs --tail 4 gateway; exit 1; }
    test "$(status "$port" v1/catalog/desk)" = 401
done
echo "PASS three production replicas, TLS, restricted database role and missing credentials"
docker stop "$id-idp" >/dev/null
for port in 19441 19442 19443; do
    test "$(status "$port" livez)" = 200
    test "$(status "$port" readyz)" = 503
    test "$(status "$port" auth/login)" = 503
done
test "$(echo "SELECT count(*) FROM events WHERE action='identity.unavailable'" | sql)" = 1
echo "PASS issuer outage blocks three replicas, one alert"

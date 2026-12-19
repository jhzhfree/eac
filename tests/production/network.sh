# Sourced by sustained.sh with a private temporary root and network.
prepare_nodes(){
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$root/pin" ./tests/production/pin
    chmod 555 "$root/pin"
    python3 - "$root" <<'PY'
import os,sys
from pathlib import Path
cpus=sorted(c for c in os.sched_getaffinity(0) if c < 64)
if len(cpus)<2:
    raise SystemExit("need disjoint load and service CPUs")
for group,ids in (("driver",cpus[:1]),("services",cpus[1:])):
    (Path(sys.argv[1])/group).write_text(hex(sum(1<<n for n in ids)))
PY
    driver=$(cat "$root/driver")
    services=$(cat "$root/services")
    echo "driver mask=$driver services mask=$services"
}

prepare_tls(){
    EAC_BENCH_SCHEMA=test_$(openssl rand -hex 12)
    export EAC_BENCH_SCHEMA
    openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -x509 -days 1 \
        -subj /CN=eac-lab -keyout "$root/ca.key" -out "$root/ca.crt" 2>/dev/null
    for node in load mock gw0 gw1 gw2; do
        dir=$root/$node
        mkdir -m 700 "$dir"
        cp "$root/ca.crt" "$dir/"
        openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$node" \
            -keyout "$dir/node.key" -out "$root/node.csr" 2>/dev/null
        printf 'subjectAltName=DNS:%s\nextendedKeyUsage=serverAuth,clientAuth\n' "$node" >"$root/ext"
        openssl x509 -req -in "$root/node.csr" -CA "$root/ca.crt" -CAkey "$root/ca.key" \
            -CAcreateserial -days 1 -extfile "$root/ext" -out "$dir/node.crt" 2>/dev/null
    done
}

start_nodes(){
    gw_password=$(openssl rand -hex 24)
    printf "CREATE ROLE bench_gateway LOGIN PASSWORD '%s';\n" "$gw_password" | sql
    for node in mock gw0 gw1 gw2; do
        set -- -e EAC_BENCH_ROLE=mock
        if [ "$node" != mock ]; then
            set -- -e EAC_BENCH_ROLE=gateway -e EAC_BENCH_SCHEMA -e EAC_TEST_REDIS -e EAC_TEST_DATABASE
        fi
        EAC_TEST_DATABASE="postgres://bench_gateway:$gw_password@db/postgres?sslmode=disable&pool_max_conns=$pool" \
        docker run --rm -d --network "$id" --name "$id-$node" --network-alias "$node" \
            -v "$root/$node:/tls:ro" -v "$root/pin:/pin:ro" -v "$root/bench:/bench:ro" \
            "$@" -e GOMAXPROCS=1 -e GOGC=200 "$runner" /pin "$services" /bench \
            -test.timeout=135m -test.v -test.run '^TestNetworkNode$' >/dev/null
    done
    for node in db cache mock gw0 gw1 gw2; do
        docker inspect -f '{{.State.Running}}' "$id-$node" | grep -qx true
        docker logs "$id-$node" 2>&1 | grep -F "verified CPU mask $services "
    done
}

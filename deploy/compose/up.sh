#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
python3 deploy/compose/init.py
python3 deploy/compose/pilot.py
export CGO_ENABLED=0 GOOS=linux
mkdir -p .pilot
go build -o .pilot/tickets ./cmd/tickets
go build -o .pilot/eac ./cmd/eac
chmod 755 .pilot/tickets .pilot/eac
npm --prefix web/apps/console ci
npm --prefix web/apps/console run build
chmod -R a+rX web/apps/console/dist
cd deploy/compose
compose() {
    docker compose -f compose.yaml -f pilot.yaml "$@"
}
compose config -q
compose up -d --wait --wait-timeout 180 postgres identity-db ticket-db redis
# Existing Casdoor containers read the new application seed only on startup.
compose up -d --wait --wait-timeout 180 --no-deps --force-recreate casdoor
compose up -d --no-deps --force-recreate tickets eac
for attempt in $(seq 1 60); do
    if curl --silent --fail --max-time 2 http://127.0.0.1:19090/readyz >/dev/null; then
        echo "EAC ready at http://127.0.0.1:19090"
        exit 0
    fi
    sleep 1
done
compose ps
exit 1

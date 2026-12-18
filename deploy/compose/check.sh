#!/bin/sh
set -eu
cd "$(dirname "$0")"
docker compose config -q
docker compose up -d --wait --wait-timeout 180
docker compose exec -T postgres psql -U eac -d eac -v ON_ERROR_STOP=1 -c 'SELECT current_database()'
docker compose exec -T redis redis-cli ping | grep -x PONG
docker compose run --rm verify

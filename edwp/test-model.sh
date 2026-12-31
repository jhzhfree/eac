#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
export EDWP_PYTHON=${EDWP_PYTHON:-$PWD/../../Octop/.venv/bin/python}
export EDWP_PROBE=$PWD/test_model.py
: "${TEST_DATABASE_URL:?use a disposable PostgreSQL instance}"
overlay=$(mktemp)
trap 'rm -f -- "$overlay"' EXIT
python3 -c 'import json,os;print(json.dumps({"Replace":{os.path.abspath("../../ai-governance-gateway/internal/gateway/edwp_test.go"):os.path.abspath("model_test.go.in")}}))' >"$overlay"
cd ../../ai-governance-gateway
go test -race -count=1 -overlay="$overlay" -run '^TestEDWPConnector$' -v ./internal/gateway

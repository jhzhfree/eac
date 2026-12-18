.PHONY: bootstrap integration
bootstrap:
	python3 deploy/compose/init.py
integration: bootstrap
	sh deploy/compose/check.sh

.PHONY: pilot pilot-test pilot-stop check
pilot:
	sh deploy/compose/up.sh
pilot-test:
	npm --prefix sdk/typescript ci
	node tests/pilot/check.mjs
pilot-stop:
	docker compose -f deploy/compose/compose.yaml -f deploy/compose/pilot.yaml down
check:
	go vet ./...
	go test -count=1 ./...

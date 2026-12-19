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

.PHONY: standard standard-test standard-mobile-test standard-integration
standard: pilot
standard-test:
	node tests/standard/check.mjs
standard-mobile-test:
	npm --prefix tests/standard ci
	EAC_TEST_MOBILE=1 node tests/standard/check.mjs
standard-integration:
	@test -n "$$EAC_TEST_DATABASE" && test -n "$$EAC_TEST_REDIS" || { echo "Set EAC_TEST_DATABASE and EAC_TEST_REDIS to isolated test services"; exit 1; }
	$(MAKE) check

.PHONY: enterprise-sdk
enterprise-sdk:
	EAC_TEST_SDK=1 $(MAKE) pilot-test

.PHONY: enterprise-test
enterprise-test:
	EAC_TEST_ENTERPRISE=1 EAC_TEST_JAVA=1 $(MAKE) enterprise-sdk

enterprise_compose = docker compose -f deploy/compose/compose.yaml -f deploy/compose/pilot.yaml -f deploy/compose/enterprise.yaml
.PHONY: enterprise enterprise-worker enterprise-stop
enterprise: standard
	$(MAKE) enterprise-worker
enterprise-worker:
	CGO_ENABLED=0 GOOS=linux go build -o .pilot/worker ./cmd/worker
	chmod 755 .pilot/worker
	python3 deploy/compose/enterprise.py
	$(enterprise_compose) config -q
	$(enterprise_compose) up -d --no-deps --force-recreate eac worker
enterprise-stop:
	$(enterprise_compose) down

.PHONY: enterprise-zone-test
enterprise-zone-test:
	EAC_TEST_ZONE=branch $(MAKE) enterprise-test
	EAC_TEST_ZONE=branch $(MAKE) standard-test

.PHONY: enterprise-ui-test enterprise-outage-test
enterprise-ui-test:
	npm --prefix tests/standard ci
	node --input-type=module -e 'process.loadEnvFile("deploy/compose/.env"); await (await import("./tests/standard/mobile.mjs")).enterprise()'
enterprise-outage-test:
	EAC_TEST_ZONE=branch EAC_TEST_OUTAGE=1 $(MAKE) standard-test

.PHONY: recovery-test failover-test
recovery-test:
	mkdir -p .pilot
	go build -o .pilot/eac4 ./cmd/eac
	sh tests/production/recovery.sh
failover-test:
	sh tests/production/failover.sh

.PHONY: capacity-test
capacity-test:
	@test -n "$$EAC_TEST_DATABASE" && test -n "$$EAC_TEST_REDIS"
	EAC_CAPACITY=1 go test -timeout 2h -count=1 -v -run '^TestReplicaTraffic$$' ./internal/pilot

.PHONY: test e2e package production-check sign verify
test: check
e2e: enterprise-zone-test
package:
	sh deploy/production/build.sh
production-check:
	sh deploy/production/check.sh
sign: production-check
	sh deploy/production/sign.sh sign
verify:
	sh deploy/production/sign.sh verify

.PHONY: cluster-test
cluster-test:
	sh tests/production/cluster.sh

.PHONY: infrastructure-check
infrastructure-check:
	sh deploy/production/images.sh

.PHONY: candidate-images
candidate-images:
	sh deploy/production/infra/build.sh

.PHONY: candidate-test
candidate-test:
	sh tests/production/candidates.sh

.PHONY: sustained-test
sustained-test:
	sh tests/production/sustained.sh

.PHONY: distributed-test
distributed-test:
	EAC_NETWORK_BENCH=1 sh tests/production/sustained.sh

.PHONY: hosts-smoke hosts-test
hosts-smoke:
	sh tests/production/hosts.sh
hosts-test:
	sh tests/production/hosts.sh --remote

.PHONY: switchover-test switchover-hosts
switchover-test switchover-hosts:
	mkdir -p .pilot
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o .pilot/eac4 ./cmd/eac
	python3 -B tests/production/switchover.py $(if $(filter switchover-hosts,$@),--remote)

.PHONY: dual-recovery-test
dual-recovery-test:
	mkdir -p .pilot
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o .pilot/eac4 ./cmd/eac
	python3 -B tests/production/dual.py

.PHONY: cache-switch-test cache-switch-hosts
cache-switch-test cache-switch-hosts:
	python3 -B tests/production/cache_switch.py $(if $(filter cache-switch-hosts,$@),--remote)

.PHONY: auto-failover-test auto-failover-hosts
auto-failover-test auto-failover-hosts:
	mkdir -p .pilot
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o .pilot/eac4 ./cmd/eac
	python3 -B tests/production/switchover.py --automatic $(if $(filter auto-failover-hosts,$@),--remote)
	python3 -B tests/production/cache_switch.py --automatic $(if $(filter auto-failover-hosts,$@),--remote)

.PHONY: election-test election-hosts
election-test election-hosts:
	mkdir -p .pilot
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o .pilot/eac4 ./cmd/eac
	python3 -B tests/production/election.py $(if $(filter election-hosts,$@),--remote)

SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

# Tool versions (ADR 0012). CI installs the same ones with `make tools`.
SQLC_VERSION          := v1.31.1
GOOSE_VERSION         := v3.30.2
OAPI_CODEGEN_VERSION  := v2.9.0
GOLANGCI_LINT_VERSION := 2.15.0
# Must equal the github.com/a-h/templ version in go.mod (ADR 0029).
TEMPL_VERSION         := v0.3.1020

BIN := $(CURDIR)/bin
export PATH := $(BIN):$(PATH)

COMPOSE := docker compose -f deploy/compose/compose.yml
# test-e2e has its own project so its `down -v` can never delete the volume of a `make up` stack.
COMPOSE_E2E := $(COMPOSE) -p shop3-e2e

RACE ?=

# Per test binary. Go's default is 10m, the same as the agent shell's cap, so a hang was cut off before Go could print where it hung.
# 8m, not 5m: internal/api's integration tests take about 4.5 minutes alone and passed 5m only on an idle machine.
TEST_TIMEOUT ?= 8m

.PHONY: help tools gen check-gen lint test test-contracts test-int test-ui test-cross-app up down demo test-e2e smoke-testnet image deploy-check

help:
	@echo "targets: tools gen check-gen lint test test-contracts test-int test-ui test-cross-app test-e2e up down demo smoke-testnet image deploy-check"

# sqlc, goose and oapi-codegen need Go 1.26 or newer; go install downloads it unless GOTOOLCHAIN=local.
tools:
	GOBIN="$(BIN)" go install github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)
	GOBIN="$(BIN)" go install github.com/pressly/goose/v3/cmd/goose@$(GOOSE_VERSION)
	GOBIN="$(BIN)" go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@$(OAPI_CODEGEN_VERSION)
	GOBIN="$(BIN)" go install github.com/a-h/templ/cmd/templ@$(TEMPL_VERSION)
	bash scripts/install-golangci-lint.sh $(GOLANGCI_LINT_VERSION) "$(BIN)"

# Each generator runs only once its config exists; later tasks add the configs.
gen:
	@ran=0; \
	if [ -e sqlc.yaml ]; then sqlc generate; ran=1; fi; \
	if [ -e internal/api/oapi-codegen.yaml ]; then oapi-codegen -config internal/api/oapi-codegen.yaml internal/api/openapi.yaml; ran=1; fi; \
	if [ -d internal/web ]; then templ generate -path internal/web; ran=1; fi; \
	if [ $$ran = 0 ]; then echo "gen: no generator configs yet, nothing to do"; fi

# Fails when generating changes any file.
check-gen:
	@before=$$(git status --porcelain); \
	$(MAKE) --no-print-directory gen; \
	after=$$(git status --porcelain); \
	if [ "$$before" != "$$after" ]; then \
		echo "check-gen: generated code is out of date, run make gen and commit:"; \
		git status --porcelain; exit 1; \
	fi

lint:
	golangci-lint run ./...

# -race needs cgo, so it is off by default and on in CI: RACE=1 make test
test:
	go test -timeout $(TEST_TIMEOUT) $(if $(filter 1,$(RACE)),-race) ./...

# forge-std and OpenZeppelin are submodules (ADR 0016); these rules check them out on a fresh clone.
CONTRACT_LIBS := contracts/lib/forge-std/src/Test.sol contracts/lib/openzeppelin-contracts/contracts/token/ERC721/ERC721.sol

contracts/lib/forge-std/src/Test.sol:
	git submodule update --init --depth 1 contracts/lib/forge-std

contracts/lib/openzeppelin-contracts/contracts/token/ERC721/ERC721.sol:
	git submodule update --init --depth 1 contracts/lib/openzeppelin-contracts

# The tests run in an image, not on a bind mount: no path conversion on Windows, no root-owned files on Linux.
test-contracts: $(CONTRACT_LIBS)
	docker build --target test -t shop3-contracts-test -f deploy/compose/contracts.Dockerfile .
	docker run --rm shop3-contracts-test

test-int: test-contracts
	go test -timeout $(TEST_TIMEOUT) -tags integration -count=1 ./...

# The deploy log's summary line (token and ShopNFT addresses) is printed even when `up --wait` fails, and the exit status is kept.
up: $(CONTRACT_LIBS)
	@status=0; $(COMPOSE) up -d --build --wait || status=$$?; $(COMPOSE) logs --no-log-prefix --tail 1 contracts-deploy; exit $$status

down:
	$(COMPOSE) down -v

# Runs the sample buyer against the stack and leaves the stack up, so the orders can be read; make down ends it.
demo: up
	go run ./examples/buyer -shop http://127.0.0.1:$${SHOP3_HTTP_PORT:-8082} -faucet-rpc http://127.0.0.1:$${SHOP3_ANVIL_PORT:-8547}
	@echo "The stack is still running: make down stops it."

# The browser tests of the shop's pages (ADR 0039) against a stack that is already up: `make up`, then this. The browser
# is the Chromium already installed for the pinned Playwright. PW_HEADED=1 shows the window.
# CI (GitHub sets CI=true) installs the pinned Chromium; a local run never downloads one (ADRs 0039, 0042).
test-ui:
	cd test/ui && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci && $(if $(CI),npx playwright install --with-deps chromium && ,)npx playwright test --project=local --project=unit

# By hand (ADR 0039, docs/development.md "Tests and tools"): the cross-app purchase journey against a running Drizzle stack and a shop on
# network-sim. The issued card goes to an owner-only file that the P4 scan reads once the journey is over and that is
# removed afterwards. The scan reads the shop's Compose logs of project SHOP3_E2E_COMPOSE_PROJECT (default shop3, the
# `make up` stack). Needs DRIZZLE_CTL and the other variables in that README section.
test-cross-app:
	@set -e; root=$$(pwd -W 2>/dev/null || pwd); secret="$$root/test/ui/.issued-card"; 	trap 'rm -f "$$secret"' EXIT; : > "$$secret"; chmod 600 "$$secret"; 	export SHOP3_CROSS_APP=1 SHOP3_UI_SECRET_FILE="$$secret"; 	status=0; 	(cd test/ui && PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm ci && npx playwright test --project=cross-app) || status=$$?; 	if [ -s "$$secret" ]; then SHOP3_E2E_COMPOSE_PROJECT=$${SHOP3_E2E_COMPOSE_PROJECT:-shop3} go test -tags e2e -count=1 -v -run 'TestP4_CrossAppRun' ./test/e2e/... || status=$$?; fi; 	exit $$status

# On failure the Postgres and deploy logs are printed, not the shop's: P4 withholds a leaked secret from its own output. The stack is always brought down; the test status is kept.
# The UI tests run first, in the same block, so a failure there also prints the logs and the P4 scan reads their traffic.
test-e2e: $(CONTRACT_LIBS)
	status=0; \
	{ $(COMPOSE_E2E) up -d --build --wait && SHOP3_UI_BASE_URL=http://localhost:$${SHOP3_HTTP_PORT:-8082} $(MAKE) --no-print-directory test-ui && SHOP3_E2E_COMPOSE_PROJECT=shop3-e2e go test -tags e2e -count=1 ./test/e2e/...; } || { status=$$?; $(COMPOSE_E2E) logs --no-color --tail=200 postgres contracts-deploy; }; \
	$(COMPOSE_E2E) down -v; \
	exit $$status

# By hand, never in CI or test-e2e (ADR 0011): reads keys and RPC settings from the environment, spends faucet funds.
smoke-testnet: $(CONTRACT_LIBS)
	bash scripts/smoke-testnet.sh

# The shop's image for the hosted deploy (deploy/k8s/shop3/README.md): tagged with the commit and as :latest, which the
# manifests name. Nothing is pushed; Drizzle's deploy script loads it into the cluster.
image:
	docker build -t shop3:$$(git rev-parse --short HEAD) -t shop3:latest .

# Renders the base with kubectl, then checks its files offline (test/deploy needs no kubectl and also runs in make test).
deploy-check:
	kubectl kustomize deploy/k8s/shop3 > /dev/null
	go test -timeout $(TEST_TIMEOUT) -count=1 ./test/deploy/...

SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help

# Tool versions (ADR 0012). CI installs the same ones with `make tools`.
SQLC_VERSION          := v1.31.1
GOOSE_VERSION         := v3.30.2
OAPI_CODEGEN_VERSION  := v2.9.0
GOLANGCI_LINT_VERSION := 2.15.0

BIN := $(CURDIR)/bin
export PATH := $(BIN):$(PATH)

COMPOSE := docker compose -f deploy/compose/compose.yml
# test-e2e has its own project so its `down -v` can never delete the volume of a `make up` stack.
COMPOSE_E2E := $(COMPOSE) -p shop3-e2e

RACE ?=

.PHONY: help tools gen check-gen lint test test-int up down test-e2e

help:
	@echo "targets: tools gen check-gen lint test test-int test-e2e up down"

# sqlc, goose and oapi-codegen need Go 1.26 or newer; go install downloads it unless GOTOOLCHAIN=local.
tools:
	GOBIN="$(BIN)" go install github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)
	GOBIN="$(BIN)" go install github.com/pressly/goose/v3/cmd/goose@$(GOOSE_VERSION)
	GOBIN="$(BIN)" go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@$(OAPI_CODEGEN_VERSION)
	bash scripts/install-golangci-lint.sh $(GOLANGCI_LINT_VERSION) "$(BIN)"

# Each generator runs only once its config exists; later tasks add the configs.
gen:
	@ran=0; \
	if [ -e sqlc.yaml ]; then sqlc generate; ran=1; fi; \
	if [ -e internal/api/oapi-codegen.yaml ]; then oapi-codegen -config internal/api/oapi-codegen.yaml internal/api/openapi.yaml; ran=1; fi; \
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
	go test $(if $(filter 1,$(RACE)),-race) ./...

test-int:
	go test -tags integration -count=1 ./...

up:
	$(COMPOSE) up -d --build --wait

down:
	$(COMPOSE) down -v

# On failure the Compose logs are printed. The stack is always brought down; the test status is kept.
test-e2e:
	status=0; \
	{ $(COMPOSE_E2E) up -d --build --wait && go test -tags e2e -count=1 ./test/e2e/...; } || { status=$$?; $(COMPOSE_E2E) logs --no-color --tail=200; }; \
	$(COMPOSE_E2E) down -v; \
	exit $$status

ENV = local
SECRETS_DIR ?= envs/secrets
SECRETS_FILE := $(SECRETS_DIR)/$(ENV).env
export SECRETS_DIR
export HOST_UID := $(shell id -u)
export HOST_GID := $(shell id -g)

# ENV is local, test or load (compose.<env>.yaml).
# Load order, later wins: envs/<env>.env -> envs/mock.env -> secrets file (if present).
ENV_FILES := envs/$(ENV).env envs/mock.env $(wildcard $(SECRETS_FILE))
# Keys defined in the loaded files. They are unset in the child environment so the files win over the shell;
# keys defined in no file still pass through from the shell.
ENV_FILE_KEYS := $(shell sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' $(ENV_FILES) | sort -u)

COMPOSE := env $(addprefix -u ,$(ENV_FILE_KEYS)) docker compose $(if $(filter load,$(ENV)),-p metering-load) -f compose.yaml -f compose.$(ENV).yaml \
	$(addprefix --env-file ,$(ENV_FILES))

.DEFAULT_GOAL := help
.PHONY: help config build up migrate down ps logs sh test run-test load run-load e2e lint fmt hooks

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-10s %s\n", $$1, $$2}'

# Dummy values for the required variables of deploy/compose.include.yaml; `config` only validates.
INCLUDE_CONFIG_ENV := METERING_IMAGE=metering-app:config METERING_POSTGRES_PASSWORD=dummy METERING_API_TOKENS=dummy-token-for-config-validation-only-0000

config: ## Validate the compose files for ENV and deploy/compose.include.yaml
	$(COMPOSE) config -q
	env $(INCLUDE_CONFIG_ENV) docker compose -f deploy/compose.include.yaml config -q

build: ## Build the app image for ENV
	$(COMPOSE) build app

# The dev image (local, test) has the toolchain, the prod image (load) only the binary (ENTRYPOINT metering).
MIGRATE_CMD := $(if $(filter local test,$(ENV)),go run ./cmd/metering migrate,migrate)

up: ## Start services in the background and wait until healthy; ENV=local also migrates
	$(COMPOSE) up -d --wait
	$(if $(filter local,$(ENV)),@$(MAKE) --no-print-directory ENV=local migrate)

migrate: ## Apply database migrations for ENV (ADR 0037)
	$(COMPOSE) run --rm app $(MIGRATE_CMD)

down: ## Stop services
	$(COMPOSE) down

ps: ## List services
	$(COMPOSE) ps

logs: ## Follow service logs
	$(COMPOSE) logs -f

sh: ## Open a shell in the app container
	$(COMPOSE) exec app sh

# Tests always run in ENV=test (separate database), whatever ENV was given.
test: ## Run tests (always ENV=test)
	@$(MAKE) --no-print-directory ENV=test run-test

# Postgres readiness is awaited by `run` through depends_on: service_healthy.
# Migrations are applied to the test database first.
# The stack is stopped afterwards; the exit code is the test run's.
# The entrypoint is set explicitly, so the run never depends on the image's own.
run-test:
	@$(COMPOSE) run --rm --entrypoint sh app -ec 'go run ./cmd/metering migrate && go test -race ./...'; status=$$?; $(COMPOSE) down; exit $$status

# Load tests (ADR 0048): k6 scenarios against the prod image, always in ENV=load. One scenario per run:
# single, batch, duplicates, outage, or all. loadtest/run.sh starts and removes the stack;
# results go to loadtest/results/ (git-ignored). Scenario parameters are LT_* variables (docs/performance.md).
SCENARIO ?= single

load: ## Run a k6 load scenario against the prod image: make load SCENARIO=single|batch|duplicates|outage|all
	@$(MAKE) --no-print-directory ENV=load run-load

run-load:
	@COMPOSE='$(COMPOSE)' SCENARIO='$(SCENARIO)' sh loadtest/run.sh

# End-to-end check (ADR 0050): the include fragment in project metering-e2e, one event from each client of
# examples/clients/ in its official image, GET /v1/usage asserted. Independent of ENV; removes everything it starts.
e2e: ## Run the end-to-end check of the include fragment and the three example clients
	@sh scripts/e2e.sh

# Redocly CLI validates the contract (ADR 0036); offline, repository mounted read-only.
REDOCLY_IMAGE := redocly/cli:2.84.0@sha256:235e87e26283b6b5f7899a82dc31417998273c550eb3eff832af800593aceadc

lint: ## Validate api/openapi.yaml, run gofmt check, go vet, golangci-lint and govulncheck
	docker run --rm --network none -e REDOCLY_TELEMETRY=off -e REDOCLY_SUPPRESS_UPDATE_NOTICE=true \
		-v "$(CURDIR):/spec:ro" -w /spec $(REDOCLY_IMAGE) lint api/openapi.yaml
	$(COMPOSE) run --rm --no-deps app sh -ec '\
		unformatted=$$(gofmt -l .); \
		if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi; \
		go vet ./...; \
		golangci-lint run ./...; \
		govulncheck ./...'

fmt: ## Format code
	$(COMPOSE) run --rm --no-deps app gofmt -w .

hooks: ## Install the pre-commit hook from .githooks/
	git config core.hooksPath .githooks

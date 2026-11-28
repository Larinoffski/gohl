ENV = local
SECRETS_DIR ?= envs/secrets
SECRETS_FILE := $(SECRETS_DIR)/$(ENV).env
export SECRETS_DIR
export HOST_UID := $(shell id -u)
export HOST_GID := $(shell id -g)

# Load order, later wins: envs/<env>.env -> envs/mock.env (local and test only) -> secrets file (if present).
ENV_FILES := envs/$(ENV).env $(if $(filter local test,$(ENV)),envs/mock.env) $(wildcard $(SECRETS_FILE))
# Keys defined in the loaded files. They are unset in the child environment so the files win over the shell;
# keys defined in no file still pass through from the shell (CI provides staging and production secrets that way).
ENV_FILE_KEYS := $(shell sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' $(ENV_FILES) | sort -u)

COMPOSE := env $(addprefix -u ,$(ENV_FILE_KEYS)) docker compose -f compose.yaml -f compose.$(ENV).yaml \
	$(addprefix --env-file ,$(ENV_FILES))

.DEFAULT_GOAL := help
.PHONY: help config build up down ps logs sh test run-test lint fmt hooks

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-10s %s\n", $$1, $$2}'

config: ## Validate compose files for ENV
	$(COMPOSE) config -q

build: ## Build the app image for ENV
	$(COMPOSE) build app

up: ## Start services in the background and wait until healthy
	$(COMPOSE) up -d --wait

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
# The stack is stopped afterwards; the exit code is the test run's.
run-test:
	@$(COMPOSE) run --rm app go test -race ./...; status=$$?; $(COMPOSE) down; exit $$status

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

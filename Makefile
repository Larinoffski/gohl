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
.PHONY: help config up down ps logs sh test lint fmt hooks

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-10s %s\n", $$1, $$2}'

config: ## Validate compose files for ENV
	$(COMPOSE) config -q

up: ## Start services in the background
	$(COMPOSE) up -d

down: ## Stop services
	$(COMPOSE) down

ps: ## List services
	$(COMPOSE) ps

logs: ## Follow service logs
	$(COMPOSE) logs -f

sh: ## Open a shell in the app container
	$(COMPOSE) exec app sh

test: ## Run tests
	@echo "test: not configured yet" >&2; exit 1

lint: ## Run linters and static analysis
	@echo "lint: not configured yet" >&2; exit 1

fmt: ## Format code
	@echo "fmt: not configured yet" >&2; exit 1

hooks: ## Install the pre-commit hook from .githooks/
	@echo "hooks: not configured yet" >&2; exit 1

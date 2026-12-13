COMPOSE ?= docker compose
INFRA_SERVICES := auth-db expense-db redis rabbitmq mailpit
APP_SERVICES := auth-service expense-service api-gateway notification-service

.DEFAULT_GOAL := help

.PHONY: help \
	infra-up infra-down infra-down-clean \
	up down \
	migrate-up migrate-down seed \
	up-migrate-seed down-migrate-clean reset \
	ps logs

help: ## Show available Makefile targets
	@echo "ExpenseMate Docker Compose & Lifecycle Targets"
	@echo ""
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2}'

infra-up: ## Start DBs (auth-db, expense-db), Redis, RabbitMQ, and Mailpit only
	$(COMPOSE) up -d --wait $(INFRA_SERVICES)

infra-down: ## Stop and remove DBs, Redis, RabbitMQ, and Mailpit (preserve volumes)
	$(COMPOSE) rm -sf $(INFRA_SERVICES)

infra-down-clean: ## Stop and remove DBs, Redis, RabbitMQ, and Mailpit and wipe volumes
	$(COMPOSE) rm -sf $(INFRA_SERVICES)
	$(COMPOSE) down -v --remove-orphans

up: ## Start DBs, Redis, RabbitMQ, Mailpit, and all backend microservices
	$(COMPOSE) up -d --build

down: ## Stop and remove DBs, Redis, RabbitMQ, Mailpit, and all backend microservices (preserve volumes)
	$(COMPOSE) down

migrate-up: ## Run up migrations for auth-service and expense-service
	$(COMPOSE) up -d --wait auth-db expense-db
	$(COMPOSE) build auth-service expense-service
	$(COMPOSE) run --rm --no-deps auth-service ./main -migrate-up
	$(COMPOSE) run --rm --no-deps expense-service ./main -migrate-up

migrate-down: ## Revert migrations for expense-service and auth-service
	$(COMPOSE) run --rm --no-deps expense-service ./main -migrate-down
	$(COMPOSE) run --rm --no-deps auth-service ./main -migrate-down

seed: ## Run admin seeding for auth-service
	$(COMPOSE) up -d --wait auth-db
	$(COMPOSE) build auth-service
	$(COMPOSE) run --rm --no-deps auth-service ./main -seed

up-migrate-seed: ## Start DBs + RabbitMQ + Redis, run migrations & seed, and start all services
	$(COMPOSE) up -d --wait $(INFRA_SERVICES)
	$(COMPOSE) build $(APP_SERVICES)
	$(COMPOSE) run --rm --no-deps auth-service ./main -migrate-up -seed
	$(COMPOSE) run --rm --no-deps expense-service ./main -migrate-up
	$(COMPOSE) up -d $(APP_SERVICES)

down-migrate-clean: ## Revert migrations, stop DBs + RabbitMQ + Redis + all services, and wipe volumes
	$(COMPOSE) run --rm --no-deps expense-service ./main -migrate-down || true
	$(COMPOSE) run --rm --no-deps auth-service ./main -migrate-down || true
	$(COMPOSE) down -v --remove-orphans

reset: down-migrate-clean up-migrate-seed ## Full clean reset: migrate down, wipe volumes, migrate up, seed, and start all services

ps: ## Show status of all containers
	$(COMPOSE) ps

logs: ## Tail logs from all containers
	$(COMPOSE) logs -f

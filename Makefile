ENV_FILE ?= .env
COMPOSE   = docker compose --env-file $(ENV_FILE) -f deploy/compose.yaml
TOOLS     = $(COMPOSE) run --rm --no-deps -T tools

GO_MODULES := api common control scheduler telemetry history notifier agent load deploy
MODULE     ?= $(GO_MODULES)
WEB_TEST_WORKERS ?= 2
TEST_ENV   := TEST_DATABASE_URL="postgres://postgres:test@localhost:5499/postgres?sslmode=disable" TEST_S3_URL=http://localhost:8333
BUF        ?= go run github.com/bufbuild/buf/cmd/buf@v1.76.0

.DEFAULT_GOAL := help
.PHONY: help up demo browser down clean logs smoke e2e load setup verify test-env check test test-sdk test-web gen build

export PATH := $(CURDIR)/.venv/bin:$(PATH)

help: ## показать эту справку
	@grep -hE '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-10s %s\n", $$1, $$2}'

up: ## собрать и запустить платформу
	@ENV_FILE=$(ENV_FILE) sh deploy/up.sh

demo: ## добавить сценарии тестового магазина
	@$(TOOLS) cg-stand demo

browser: ## собрать образ с браузером (больше гигабайта) и добавить сценарий с ним
	$(COMPOSE) build canary-browser
	@$(TOOLS) cg-stand demo -browser

down: ## остановить, данные останутся
	$(COMPOSE) --profile '*' down

clean: ## остановить и удалить все данные
	@printf 'All runs, scenarios, keys and files will be deleted. Type yes: '; read answer; test "$$answer" = yes
	$(COMPOSE) --profile '*' down -v

logs: ## журнал сервисов, SERVICE=history только одного
	$(COMPOSE) logs -f --tail 100 $(SERVICE)

smoke: ## проверить главный путь на работающем стенде, около минуты
	@$(TOOLS) cg-stand smoke

e2e: ## сломать отдельный стенд и проверить, что ничего не потерялось, около 20 минут
	@sh deploy/e2e.sh $(ONLY)

load: ## нагрузка: 200 канареек, 2000 событий в секунду, 10 минут; отчёт в docs/load-report.md
	@sh deploy/load.sh $(LOAD)

setup: ## один раз: пакеты интерфейса, инструменты Python в .venv, браузер для тестов
	cd web && npm ci --no-fund --no-audit && npx playwright install chromium
	python3 -m venv .venv
	.venv/bin/pip install -q -e 'sdk/python[dev]' playwright==1.66.1
	.venv/bin/playwright install chromium

verify: ## все проверки кода подряд; базу для тестов поднимет и погасит сам
	docker compose -f deploy/compose.test.yaml up -d --wait
	@trap 'docker compose -f deploy/compose.test.yaml down -v >/dev/null 2>&1' EXIT; \
		export CI=1 DOCKER_TEST=1 $(TEST_ENV); $(MAKE) check test test-sdk test-web && echo && echo "All checks passed"

test-env: ## поднять Postgres и S3 для тестов
	docker compose -f deploy/compose.test.yaml up -d --wait
	@echo 'export $(TEST_ENV)'

check: ## формат, vet и staticcheck; MODULE=agent только один
	@set -e; for m in $(MODULE); do echo "== $$m"; \
		test -z "$$(gofmt -l $$m | grep -v /gen/)" || { gofmt -l $$m; exit 1; }; \
		(cd $$m && go vet ./... && go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...); done

test: ## тесты Go; без TEST_DATABASE_URL и TEST_S3_URL часть пропускается
	@set -e; for m in $(MODULE); do echo "== $$m"; (cd $$m && go test -race -count=1 ./...); done

test-sdk: ## тесты SDK, магазина и канареек
	cd sdk/python && ruff check . && mypy --strict src && python3 -m pytest -q
	cd sdk && ruff check . && python3 -m pytest -q tests

test-web: ## проверка типов, стиля, тесты и браузер
	cd web && npm ci --no-fund --no-audit && npm run check && npm run lint && npm test && npm run e2e -- --workers=$(WEB_TEST_WORKERS)

gen: ## собрать код и описание API из proto
	cd web && npm ci --no-fund --no-audit
	cd api && export GOWORK=off && $(BUF) lint && $(BUF) generate
	cd api/tools && GOWORK=off go run ./openapi30 ../gen/openapi/canaryguard.yaml ../openapi.files.yaml

build: ## бинарники в bin/
	@set -e; mkdir -p bin; for m in control scheduler telemetry history notifier agent load; do go build -o bin/cg-$$m ./$$m/cmd/cg-$$m; done

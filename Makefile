BIN := bin/app

# Каталог для dev-инструментов. Инструменты ставятся сюда через `make tools`
# и НЕ попадают в go.mod (иначе в модуль приезжают лишние зависимости).
GOBIN := $(shell go env GOBIN)
ifeq ($(GOBIN),)
GOBIN := $(shell go env GOPATH)/bin
endif

GOOSE         := $(GOBIN)/goose
GOOSE_VERSION := v3.27.2

# Параметры миграций (goose). DATABASE_URL берётся из окружения (или .env).
GOOSE_DRIVER        ?= postgres
GOOSE_DBSTRING      ?= $(DATABASE_URL)
GOOSE_MIGRATION_DIR ?= migrations
export GOOSE_DRIVER
export GOOSE_DBSTRING

.PHONY: help build run test vet lint fmt tidy tools \
        migrate-up migrate-down migrate-status migrate-create migrate-reset guard-db \
        up down down-v local-up local-down local-status clean \
        pilot-up pilot-down pilot-status pilot-backup pilot-check

## help: показать список целей
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## /  /'

## build: собрать бинарь в bin/app
build:
	go build -trimpath -o $(BIN) ./cmd

## run: запустить только бинарь (нужен свой Postgres в DATABASE_URL; весь стек — make up)
run:
	go run ./cmd

## adduser: завести учётную запись (ARGS="-login=admin -role=super -name=Имя")
adduser:
	go run ./cmd/adduser $(ARGS)

## test: прогнать тесты
test:
	go test ./...

## vet: go vet
vet:
	go vet ./...

## fmt: отформатировать код
fmt:
	gofmt -w cmd internal

## lint: проверка форматирования + go vet (без внешних линтеров)
lint:
	@unformatted=$$(gofmt -l cmd internal); \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt: требуется форматирование:"; echo "$$unformatted"; exit 1; \
	fi
	go vet ./...

## tidy: привести go.mod/go.sum в порядок
tidy:
	go mod tidy

## tools: установить dev-инструменты (goose) в $(GOBIN)
tools: $(GOOSE)

$(GOOSE):
	go install github.com/pressly/goose/v3/cmd/goose@$(GOOSE_VERSION)

## migrate-up: применить все миграции
migrate-up: $(GOOSE) guard-db
	$(GOOSE) -dir $(GOOSE_MIGRATION_DIR) up

## migrate-down: откатить последнюю миграцию
migrate-down: $(GOOSE) guard-db
	$(GOOSE) -dir $(GOOSE_MIGRATION_DIR) down

## migrate-status: показать статус миграций
migrate-status: $(GOOSE) guard-db
	$(GOOSE) -dir $(GOOSE_MIGRATION_DIR) status

## migrate-reset: откатить все миграции
migrate-reset: $(GOOSE) guard-db
	$(GOOSE) -dir $(GOOSE_MIGRATION_DIR) reset

## migrate-create: создать миграцию — make migrate-create name=<имя>
migrate-create: $(GOOSE)
	@test -n "$(name)" || { echo "usage: make migrate-create name=<имя>"; exit 1; }
	$(GOOSE) -dir $(GOOSE_MIGRATION_DIR) create $(name) sql

guard-db:
	@test -n "$(GOOSE_DBSTRING)" || { echo "DATABASE_URL не задан — он нужен для миграций"; exit 1; }

## up: поднять весь локальный стек (БД + миграции + сид admin + app на :8080)
up:
	docker compose up --build

## down: остановить стек (данные БД сохраняются)
down:
	docker compose down

## down-v: остановить стек и стереть данные БД (чистый старт)
down-v:
	docker compose down -v

## clean: удалить артефакты сборки
clean:
	rm -rf bin

## local-up: запустить без Docker (Go + PostgreSQL 16), данные в .local/
local-up:
	bash scripts/local.sh up

## local-down: остановить локальное приложение и БД, сохранив данные
local-down:
	bash scripts/local.sh down

## local-status: проверить локальное приложение и БД
local-status:
	bash scripts/local.sh status

## pilot-up: запустить/обновить отдельный пилот на :8082, состояние в .pilot/
pilot-up:
	python3 scripts/pilot.py up

## pilot-down: остановить пилот, сохранив данные, версии и бэкапы
pilot-down:
	python3 scripts/pilot.py down

## pilot-status: проверить процессы и готовность пилота
pilot-status:
	python3 scripts/pilot.py status

## pilot-backup: создать согласованный бэкап работающего пилота
pilot-backup:
	python3 scripts/pilot.py backup

## pilot-check: проверить вместимость, подачи и другие инварианты БД
pilot-check:
	python3 scripts/pilot.py check

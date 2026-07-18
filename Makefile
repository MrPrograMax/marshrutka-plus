BIN := bin/app

.PHONY: build run test vet lint fmt tidy docker-up docker-down clean

## build: собрать бинарь в bin/app
build:
	go build -trimpath -o $(BIN) ./cmd

## run: запустить приложение локально
run:
	go run ./cmd

## test: прогнать тесты
test:
	go test ./...

## vet: go vet
vet:
	go vet ./...

## fmt: отформатировать код
fmt:
	gofmt -w .

## lint: проверка форматирования + go vet (stdlib-only, без внешних линтеров)
lint:
	@unformatted=$$(gofmt -l .); \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt: требуется форматирование:"; echo "$$unformatted"; exit 1; \
	fi
	go vet ./...

## tidy: привести go.mod/go.sum в порядок
tidy:
	go mod tidy

## docker-up: поднять локальное окружение (app + PostgreSQL)
docker-up:
	docker compose up -d --build

## docker-down: остановить локальное окружение
docker-down:
	docker compose down

## clean: удалить артефакты сборки
clean:
	rm -rf bin

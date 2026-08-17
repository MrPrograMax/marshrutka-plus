# --- build ---
FROM golang:1.26-alpine AS build

WORKDIR /src

# Кэшируем зависимости отдельным слоем.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/app ./cmd

# --- migrate (dev/compose): goose + миграции, отдельным слоем, не в go.mod ---
FROM golang:1.26-alpine AS migrate

WORKDIR /src
RUN go install github.com/pressly/goose/v3/cmd/goose@v3.27.2
COPY migrations ./migrations
# GOOSE_DRIVER/GOOSE_DBSTRING приходят из окружения (compose).
ENTRYPOINT ["goose", "-dir", "/src/migrations", "up"]

# --- run ---
FROM alpine:3.20

RUN apk add --no-cache ca-certificates \
    && adduser -D -u 10001 app
USER app

COPY --from=build /out/app /app/app

EXPOSE 8080
ENTRYPOINT ["/app/app"]

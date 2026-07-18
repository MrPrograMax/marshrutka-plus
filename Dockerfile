# --- build ---
FROM golang:1.26-alpine AS build

WORKDIR /src

# Кэшируем зависимости отдельным слоем. go.sum появится с первой зависимостью.
COPY go.mod ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/app ./cmd

# --- run ---
FROM alpine:3.20

RUN apk add --no-cache ca-certificates \
    && adduser -D -u 10001 app
USER app

COPY --from=build /out/app /app/app

EXPOSE 8080
ENTRYPOINT ["/app/app"]

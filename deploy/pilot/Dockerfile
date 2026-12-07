# Official multi-platform image manifests, verified on 2026-12-07.
FROM golang:1.26.11-alpine3.24@sha256:ecb67f987aa1a57794c91d19ade7ae0209f2f0f5496aaef9e6ae85ddf92d02ab AS build
WORKDIR /src
ENV CGO_ENABLED=0
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN go build -trimpath -o /out/app ./cmd \
    && go build -trimpath -o /out/adduser ./cmd/adduser \
    && GOBIN=/out go install -tags=no_clickhouse,no_mssql,no_mysql,no_libsql,no_sqlite3,no_vertica,no_ydb github.com/pressly/goose/v3/cmd/goose@v3.27.2

FROM alpine:3.22.8@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
RUN apk add --no-cache ca-certificates \
    && adduser -D -u 10001 app
ARG RELEASE_SHA
RUN test "${#RELEASE_SHA}" -eq 40 \
    && case "$RELEASE_SHA" in *[!0-9a-f]*) exit 1 ;; esac \
    && mkdir -p /app \
    && printf '%s\n' "$RELEASE_SHA" > /app/release.sha
LABEL org.opencontainers.image.source="https://github.com/MrPrograMax/marshrutka-plus" \
      org.opencontainers.image.revision="$RELEASE_SHA"
COPY --from=build /out/app /out/adduser /app/
COPY --from=build /out/goose /usr/local/bin/goose
COPY migrations /app/migrations
COPY scripts/pilot-check.sql /app/pilot-check.sql
USER app
WORKDIR /app
EXPOSE 8080
ENTRYPOINT ["/app/app"]

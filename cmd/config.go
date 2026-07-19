package main

import (
	"log/slog"
	"os"
	"time"
)

// config — конфигурация приложения из переменных окружения.
// Секреты и DSN приходят только из окружения, в код и логи не попадают.
type config struct {
	Addr            string        // адрес HTTP-сервера, APP_ADDR
	DatabaseURL     string        // DSN PostgreSQL, DATABASE_URL (пусто — без БД)
	DBDriver        string        // имя зарегистрированного драйвера, DB_DRIVER
	ShutdownTimeout time.Duration // таймаут graceful shutdown
}

func loadConfig() config {
	return config{
		Addr:            env("APP_ADDR", ":8080"),
		DatabaseURL:     env("DATABASE_URL", ""),
		DBDriver:        env("DB_DRIVER", "pgx"),
		ShutdownTimeout: 10 * time.Second,
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func logLevel() slog.Level {
	switch os.Getenv("LOG_LEVEL") {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

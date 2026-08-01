// Package config загружает конфигурацию приложения из переменных окружения.
package config

import (
	"log/slog"
	"os"
	"time"
)

// Config — конфигурация приложения. Секреты и DSN приходят только из окружения.
type Config struct {
	Addr            string        // адрес HTTP-сервера, APP_ADDR
	DatabaseURL     string        // DSN PostgreSQL, DATABASE_URL (пусто — без БД)
	DBDriver        string        // имя зарегистрированного драйвера, DB_DRIVER
	ShutdownTimeout time.Duration // таймаут graceful shutdown
	LogLevel        slog.Level    // уровень логирования, LOG_LEVEL
	SessionTTL      time.Duration // время жизни сессии оператора
	SecureCookies   bool          // ставить Secure на куки сессии, APP_SECURE_COOKIES (true за TLS-прокси)
	BoardURL        string        // URL AJAX-эндпоинта табло аэропорта, BOARD_URL (пусто — ручной режим)
	BoardInterval   time.Duration // период опроса табло
}

// Load читает конфигурацию из окружения, подставляя значения по умолчанию.
func Load() Config {
	return Config{
		Addr:            env("APP_ADDR", ":8080"),
		DatabaseURL:     env("DATABASE_URL", ""),
		DBDriver:        env("DB_DRIVER", "pgx"),
		ShutdownTimeout: 10 * time.Second,
		LogLevel:        logLevel(env("LOG_LEVEL", "info")),
		SessionTTL:      12 * time.Hour,
		SecureCookies:   env("APP_SECURE_COOKIES", "") == "true",
		BoardURL:        env("BOARD_URL", ""),
		BoardInterval:   2 * time.Minute,
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func logLevel(s string) slog.Level {
	switch s {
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

package config

import (
	"testing"
	"time"
)

func TestNotificationDefaults(t *testing.T) {
	t.Setenv("APP_NOTIFY_DEMO", "")
	for _, invalid := range []string{"", "0s", "-1s", "invalid"} {
		t.Setenv("APP_NOTIFY_TICK", invalid)
		t.Setenv("APP_NOTIFY_BUFFER", invalid)
		cfg := Load()
		if cfg.NotifyDemo || cfg.NotifyTick != 30*time.Second || cfg.NotifyBuffer != 5*time.Minute {
			t.Fatalf("небезопасные значения для %q", invalid)
		}
	}
	t.Setenv("APP_NOTIFY_DEMO", "true")
	t.Setenv("APP_NOTIFY_TICK", "1s")
	t.Setenv("APP_NOTIFY_BUFFER", "2m")
	cfg := Load()
	if !cfg.NotifyDemo || cfg.NotifyTick != time.Second || cfg.NotifyBuffer != 2*time.Minute {
		t.Fatal("явные настройки не применились")
	}
}

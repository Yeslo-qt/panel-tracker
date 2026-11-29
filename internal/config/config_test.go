package config

import (
	"strings"
	"testing"
)

func TestTraySettingsDefaults(t *testing.T) {
	for _, key := range []string{"PT_TRAY_ENABLED", "PT_MINIMIZE_TO_TRAY", "PT_NOTIFICATIONS_ENABLED"} {
		t.Setenv(key, "")
	}
	t.Setenv("PT_DATABASE_URL", "postgres://localhost/paneltracker")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.TrayEnabled || !cfg.MinimizeToTray || !cfg.NotificationsEnabled {
		t.Fatalf("tray settings must be on by default: %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestTraySettingsParseBooleans(t *testing.T) {
	t.Setenv("PT_DATABASE_URL", "postgres://localhost/paneltracker")
	t.Setenv("PT_TRAY_ENABLED", "off")
	t.Setenv("PT_MINIMIZE_TO_TRAY", "0")
	t.Setenv("PT_NOTIFICATIONS_ENABLED", "false")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TrayEnabled || cfg.MinimizeToTray || cfg.NotificationsEnabled {
		t.Fatalf("expected all three settings off: %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	t.Setenv("PT_TRAY_ENABLED", "yes")
	t.Setenv("PT_NOTIFICATIONS_ENABLED", "ON")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.TrayEnabled || !cfg.NotificationsEnabled {
		t.Fatalf("yes/ON must be accepted: %+v", cfg)
	}
}

func TestTraySettingsRejectTypos(t *testing.T) {
	for _, key := range []string{"PT_TRAY_ENABLED", "PT_MINIMIZE_TO_TRAY", "PT_NOTIFICATIONS_ENABLED"} {
		t.Run(key, func(t *testing.T) {
			for _, other := range []string{"PT_TRAY_ENABLED", "PT_MINIMIZE_TO_TRAY", "PT_NOTIFICATIONS_ENABLED"} {
				t.Setenv(other, "")
			}
			t.Setenv(key, "sometimes")
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("expected an error naming %s, got %v", key, err)
			}
		})
	}
}

func TestValidateTrayDependencies(t *testing.T) {
	cases := []struct {
		name     string
		minimize bool
		notify   bool
	}{
		{"minimize without tray", true, false},
		{"notifications without tray", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				DatabaseURL: "postgres://localhost/paneltracker", ImportMode: "auto",
				DriftPolicy: "report", LogLevel: "info", LogFormat: "text",
				TrayEnabled: false, MinimizeToTray: tc.minimize, NotificationsEnabled: tc.notify,
			}
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), "PT_TRAY_ENABLED") {
				t.Fatalf("expected a dependency error, got %v", err)
			}
		})
	}
}

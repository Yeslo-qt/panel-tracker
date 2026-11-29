package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel-tracker/internal/config"
	"panel-tracker/internal/logging"
)

func TestGetRecentLogsReturnsTailAndRedacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel-tracker.log")
	content := "first\nPT_SMTP_PASSWORD=<secret>\nlast\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	a := &App{cfg: &config.Config{LogFile: path}}

	got, err := a.GetRecentLogs(2)
	if err != nil {
		t.Fatalf("GetRecentLogs: %v", err)
	}
	if strings.Contains(got, "<secret>") {
		t.Fatalf("secret reached the diagnostics view: %q", got)
	}
	if !strings.Contains(got, logging.Redacted) {
		t.Fatalf("expected a redaction marker, got %q", got)
	}
	if strings.Contains(got, "first") {
		t.Fatalf("line limit was ignored: %q", got)
	}
}

func TestGetRecentLogsMissingFileIsEmpty(t *testing.T) {
	a := &App{cfg: &config.Config{LogFile: filepath.Join(t.TempDir(), "absent.log")}}
	got, err := a.GetRecentLogs(10)
	if err != nil {
		t.Fatalf("GetRecentLogs: %v", err)
	}
	if got != "" {
		t.Fatalf("want an empty string, got %q", got)
	}
}

package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupWritesConsoleAndJSONFile(t *testing.T) {
	dir := t.TempDir()
	var console bytes.Buffer

	logger, closer, err := Setup(Options{Dir: dir, Level: "debug", Format: FormatText, Console: &console})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	logger.Debug("debug detail", "panel_number", "N001")
	logger.Info("panel status changed",
		"op", "change_status",
		"panel_number", "N001",
		"status_from", "ready_to_send",
		"status_to", "sent_to_client",
	)
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if !strings.Contains(console.String(), "panel status changed") {
		t.Fatalf("console output does not contain the message:\n%s", console.String())
	}
	if !strings.Contains(console.String(), "status_to=sent_to_client") {
		t.Fatalf("console output is not the text format:\n%s", console.String())
	}

	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	lines := nonEmptyLines(string(raw))
	if len(lines) != 2 {
		t.Fatalf("want 2 JSON lines, got %d:\n%s", len(lines), raw)
	}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, line)
		}
		if rec["msg"] == "" {
			t.Fatalf("log line has no msg: %s", line)
		}
	}
	if !strings.Contains(string(raw), `"status_to":"sent_to_client"`) {
		t.Fatalf("file does not contain structured attributes:\n%s", raw)
	}
}

func TestSetupHonoursLevel(t *testing.T) {
	var console bytes.Buffer
	logger, closer, err := Setup(Options{Dir: t.TempDir(), Level: "warn", Format: FormatJSON, Console: &console})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	logger.Debug("debug is filtered")
	logger.Info("info is filtered")
	logger.Warn("warn is visible")
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	out := console.String()
	if strings.Contains(out, "filtered") {
		t.Fatalf("messages below the configured level reached the console:\n%s", out)
	}
	if !strings.Contains(out, "warn is visible") {
		t.Fatalf("the warn message is missing:\n%s", out)
	}
}

func TestParseSettings(t *testing.T) {
	for raw, want := range map[string]slog.Level{
		"": slog.LevelInfo, "info": slog.LevelInfo, "DEBUG": slog.LevelDebug,
		"warning": slog.LevelWarn, "error": slog.LevelError,
	} {
		got, err := ParseLevel(raw)
		if err != nil || got != want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	if _, err := ParseLevel("trace"); err == nil {
		t.Error("ParseLevel accepted an unknown level")
	}
	if f, err := ParseFormat("JSON"); err != nil || f != FormatJSON {
		t.Errorf("ParseFormat(JSON) = %q, %v", f, err)
	}
	if _, err := ParseFormat("xml"); err == nil {
		t.Error("ParseFormat accepted an unknown format")
	}
}

func TestRedactText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		bad  []string
	}{
		{"connection string", "cannot reach postgres://user:xxxxx@localhost:5432/db", []string{"xxxxx"}},
		{"bearer token", "request failed: Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig", []string{"eyJhbGciOiJIUzI1NiJ9"}},
		{"env assignment", "PT_SMTP_PASSWORD=<secret>", []string{"<secret>"}},
		{"key value", "password: s3cr3t; retrying", []string{"s3cr3t"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactText(tc.in)
			for _, bad := range tc.bad {
				if strings.Contains(got, bad) {
					t.Fatalf("secret %q survived redaction: %q", bad, got)
				}
			}
			if !strings.Contains(got, Redacted) {
				t.Fatalf("no redaction marker in %q", got)
			}
		})
	}
	if got := RedactText("panel N001 moved to 03_Sent_To_Client"); got != "panel N001 moved to 03_Sent_To_Client" {
		t.Fatalf("ordinary text was changed: %q", got)
	}
}

func TestHandlerRedactsAttributesAndErrors(t *testing.T) {
	var console bytes.Buffer
	logger, closer, err := Setup(Options{Dir: t.TempDir(), Level: "debug", Console: &console})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	logger.Info("secret resolved",
		"password", "hunter2",
		"smtp_password", "hunter3",
		"webhook_url", "https://example.com/hook?token=abc",
		"err", errors.New("connect postgres://user:xxxxx@localhost:5432/paneltracker"),
	)
	logger.With("client_secret", "graph-secret").Info("nested", slog.Group("creds", "token", "group-token"))
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	out := console.String()
	for _, bad := range []string{"hunter2", "hunter3", "xxxxx", "graph-secret", "group-token", "token=abc"} {
		if strings.Contains(out, bad) {
			t.Fatalf("secret %q reached the log:\n%s", bad, out)
		}
	}
	if strings.Count(out, Redacted) < 5 {
		t.Fatalf("expected every sensitive value to be replaced:\n%s", out)
	}
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

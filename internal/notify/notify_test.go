package notify

import (
	"path/filepath"
	"strings"
	"testing"

	"panel-tracker/internal/core"
	"panel-tracker/internal/watcher"
)

func TestFromPanelMilestones(t *testing.T) {
	cases := []struct {
		name     string
		event    core.Event
		want     bool
		title    string
		level    Level
		contains string
	}{
		{
			name: "sent to client", event: core.Event{Kind: core.EventStatusChanged, PanelID: "N001", To: core.StatusSentToClient},
			want: true, title: "Отправлено клиенту", level: LevelInfo, contains: "N001",
		},
		{
			name: "ready to send", event: core.Event{Kind: core.EventStatusChanged, PanelID: "N002", To: core.StatusReadyToSend},
			want: true, title: "Готово к отправке", level: LevelInfo, contains: "N002",
		},
		{
			name: "problem", event: core.Event{Kind: core.EventStatusChanged, PanelID: "N003", To: core.StatusProblem},
			want: true, title: "Проблема с панелью", level: LevelWarning, contains: "N003",
		},
		{
			name: "routine status", event: core.Event{Kind: core.EventStatusChanged, PanelID: "N004", To: core.StatusHold},
			want: false,
		},
		{
			name: "mail accepted", event: core.Event{Kind: core.EventDispatch, PanelID: "N005", Message: "sent"},
			want: true, title: "Письмо отправлено", level: LevelInfo, contains: "N005",
		},
		{
			name: "mail failed", event: core.Event{Kind: core.EventDispatch, PanelID: "N006", Message: "failed: smtp refused"},
			want: true, title: "Ошибка отправки", level: LevelError, contains: "smtp refused",
		},
		{
			name: "mail unconfirmed", event: core.Event{Kind: core.EventDispatch, PanelID: "N007", Message: "unconfirmed"},
			want: true, title: "Отправка не подтверждена", level: LevelWarning,
		},
		{
			name: "mail queued", event: core.Event{Kind: core.EventDispatch, PanelID: "N008", Message: "queued"},
			want: false,
		},
		{
			name: "file sync failed", event: core.Event{Kind: core.EventFSState, PanelID: "N009", FSState: core.FSFailed, FSError: "access denied"},
			want: true, title: "Ошибка синхронизации файлов", level: LevelError, contains: "access denied",
		},
		{
			name: "file sync pending", event: core.Event{Kind: core.EventFSState, PanelID: "N010", FSState: core.FSPending},
			want: false,
		},
		{
			name: "database reconnect", event: core.Event{Kind: core.EventResync},
			want: true, title: "Связь с базой данных", level: LevelWarning,
		},
		{
			name: "intake rejected", event: core.Event{Kind: core.EventIntake, Message: "bad.dwg: rejected (no panel number)"},
			want: true, title: "Ошибка импорта файла", level: LevelWarning, contains: "bad.dwg",
		},
		{
			name: "intake done", event: core.Event{Kind: core.EventIntake, Message: "good.dwg: done"},
			want: false,
		},
		{
			name: "malformed intake", event: core.Event{Kind: core.EventIntake, Message: ""},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, ok := FromPanel(tc.event)
			if ok != tc.want {
				t.Fatalf("FromPanel ok = %v, want %v (message %+v)", ok, tc.want, m)
			}
			if !ok {
				return
			}
			if m.Title != tc.title || m.Level != tc.level {
				t.Fatalf("got %q/%s, want %q/%s", m.Title, m.Level, tc.title, tc.level)
			}
			if tc.contains != "" && !strings.Contains(m.Body, tc.contains) {
				t.Fatalf("body %q does not contain %q", m.Body, tc.contains)
			}
			if m.Body == "" {
				t.Fatal("empty body")
			}
		})
	}
}

func TestFromWatcher(t *testing.T) {
	path := filepath.Join("00_Inbox", "N001.pdf")
	cases := []struct {
		name  string
		event watcher.Event
		want  bool
		title string
		level Level
	}{
		{
			name: "duplicate print", event: watcher.Event{Type: watcher.EventDuplicate, PanelID: "N001", Path: path},
			want: true, title: "Дубликат чертежа", level: LevelWarning,
		},
		{
			name: "identical print", event: watcher.Event{Type: watcher.EventDuplicate, PanelID: "N001", Path: path, Identical: true},
			want: true, title: "Дубликат чертежа", level: LevelWarning,
		},
		{
			name: "error", event: watcher.Event{Type: watcher.EventError, Message: "cannot watch folder"},
			want: true, title: appTitle, level: LevelError,
		},
		{
			name: "empty error", event: watcher.Event{Type: watcher.EventError},
			want: true, title: appTitle, level: LevelError,
		},
		{
			name: "registered panel", event: watcher.Event{Type: watcher.EventRegistered, PanelID: "N001"},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, ok := FromWatcher(tc.event)
			if ok != tc.want {
				t.Fatalf("FromWatcher ok = %v, want %v (message %+v)", ok, tc.want, m)
			}
			if !ok {
				return
			}
			if m.Title != tc.title || m.Level != tc.level || m.Body == "" {
				t.Fatalf("unexpected message: %+v", m)
			}
		})
	}
}

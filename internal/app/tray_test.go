package app

import (
	"testing"

	"panel-tracker/internal/notify"
)

func TestHideOnClose(t *testing.T) {
	cases := []struct {
		name           string
		minimizeToTray bool
		trayActive     bool
		quitting       bool
		want           bool
	}{
		{"tray mode", true, true, false, true},
		{"tray disabled by config", false, true, false, false},
		{"icon unavailable", true, false, false, false},
		{"explicit quit wins", true, true, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hideOnClose(tc.minimizeToTray, tc.trayActive, tc.quitting); got != tc.want {
				t.Fatalf("hideOnClose = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNotifyWithoutTrayIsNoop(t *testing.T) {
	a := &App{}
	a.notifyMessage(notify.Message{Title: "title", Body: "body", Level: notify.LevelInfo}, "N001")
	if a := (&Runtime{a: a}).TraySummary(); a != "" {
		t.Fatalf("summary without a service must be empty, got %q", a)
	}
}

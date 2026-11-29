package tray

import "testing"

func TestDisabledTrayIsSafe(t *testing.T) {
	var zero *Tray
	if zero.Active() {
		t.Fatal("nil tray must be inactive")
	}
	zero.Notify("title", "body")
	zero.Stop()

	tr := Start(Options{Enabled: false, Notifications: true})
	if tr.Active() {
		t.Fatal("disabled tray must not create an icon")
	}
	tr.Notify("title", "body")
	tr.Stop()
	tr.Stop()
}

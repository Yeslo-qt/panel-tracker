package app

import (
	"context"
	"fmt"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"panel-tracker/internal/notify"
	"panel-tracker/internal/tray"
)

// AttachTray connects the notification-area icon. It must be called before wails.Run; the icon's
// callbacks target this App's runtime, which is deliberately not bound to JavaScript.
func (r *Runtime) AttachTray(t *tray.Tray) { r.a.tray = t }

// BeforeClose is options.App.OnBeforeClose. On Windows Wails calls it from Quit(), so it covers
// both the window's X button and an explicit quit request from other code.
func (r *Runtime) BeforeClose(ctx context.Context) (prevent bool) {
	a := r.a
	if a == nil || a.cfg == nil {
		return false
	}
	if !hideOnClose(a.cfg.MinimizeToTray, a.tray.Active(), a.quitting.Load()) {
		return false
	}
	a.log.Info("window hidden to tray", "op", "window", "worker", "tray")
	wruntime.WindowHide(ctx)
	if a.trayHidden.CompareAndSwap(false, true) {
		a.tray.Notify("Panel Tracker", "Приложение свёрнуто в трей. Выход — в меню значка.")
	}
	return true
}

// Quit is the normal exit path: it marks the intent so BeforeClose does not turn it into a hide,
// then lets Wails shut down all hooks and cancel the background workers.
func (r *Runtime) Quit() {
	a := r.a
	a.quitting.Store(true)
	a.log.Info("quit requested", "op", "shutdown", "worker", "tray")
	wruntime.Quit(a.ctx)
}

// ShowWindow restores the window and raises it above other applications. It is used by the tray
// menu, by balloon clicks and by notification activation.
func (r *Runtime) ShowWindow() {
	ctx := r.a.ctx
	wruntime.WindowUnminimise(ctx)
	wruntime.WindowShow(ctx)
	// Toggling the topmost flag is the reliable way to bring an existing Wails window forward.
	wruntime.WindowSetAlwaysOnTop(ctx, true)
	wruntime.WindowSetAlwaysOnTop(ctx, false)
}

// TraySummary is evaluated when the tray menu opens. The timeout keeps a slow database from
// freezing the icon; on error the menu shows an honest placeholder.
func (r *Runtime) TraySummary() string {
	a := r.a
	if a == nil || a.svc == nil || a.runCtx == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(a.runCtx, 2*time.Second)
	defer cancel()
	p, err := a.svc.Progress(ctx)
	if err != nil {
		a.log.Warn("tray summary failed", "op", "tray", "err", err)
		return "Статус недоступен"
	}
	return fmt.Sprintf("Всего %d · отправлено %d (%.1f%%)", p.Total, p.Sent, p.Percent)
}

// notifyMessage sends the notification through the tray and logs the decision without the body:
// it may contain file names and mail provider errors.
func (a *App) notifyMessage(m notify.Message, panelID string) {
	if a.tray == nil {
		return
	}
	a.log.Info("native notification", "op", "notify", "panel_number", panelID,
		"level", m.Level.String(), "title", m.Title)
	a.tray.Notify(m.Title, m.Body)
}

// hideOnClose is the pure part of the window lifecycle: an explicit quit always wins, and hiding
// is only possible while a real tray icon exists to restore the window.
func hideOnClose(minimizeToTray, trayActive, quitting bool) bool {
	return minimizeToTray && trayActive && !quitting
}

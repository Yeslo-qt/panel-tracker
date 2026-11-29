// Package tray shows the notification-area icon: a menu (open window, quick status, logs, exit)
// and native balloon notifications. The Windows implementation lives in tray_windows.go; on
// other platforms every method is a no-op so the rest of the application needs no build tags.
package tray

import "log/slog"

// Actions are the callbacks behind the tray menu. They run on the tray's own goroutine and must
// return quickly: the calls into Wails are marshalled to the UI thread by the runtime.
type Actions struct {
	Open     func()        // restore and focus the main window
	OpenLogs func()        // open the log folder in Explorer
	Quit     func()        // leave the application (cancels workers and closes the database)
	Summary  func() string // short status line shown in the menu, may be nil
}

// Options configures the icon. Notifications are delivered through the icon, so they need
// Enabled as well; config.Validate enforces that combination.
type Options struct {
	Enabled       bool
	Notifications bool
	Tooltip       string
	Actions       Actions
	Log           *slog.Logger
}

// Tray is a notification-area icon. The zero value and a nil *Tray are valid no-ops.
type Tray struct {
	opts Options
	impl *impl
}

// Start creates the icon. A failure is logged and leaves a no-op tray: a missing icon must
// never prevent the application from starting.
func Start(opts Options) *Tray {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	t := &Tray{opts: opts}
	if !opts.Enabled {
		return t
	}
	im, err := start(opts)
	if err != nil {
		opts.Log.Warn("tray icon unavailable", "op", "tray", "err", err)
		return t
	}
	if im == nil { // non-Windows builds have no notification area icon
		return t
	}
	t.impl = im
	opts.Log.Info("tray icon ready", "op", "tray", "notifications", opts.Notifications)
	return t
}

// Active reports whether the icon exists. The window may only hide into an active tray,
// otherwise the user would have no way to bring it back.
func (t *Tray) Active() bool { return t != nil && t.impl != nil }

// Stop removes the icon and releases the tray thread. It is safe to call more than once.
func (t *Tray) Stop() {
	if t == nil || t.impl == nil {
		return
	}
	t.impl.stop()
	t.impl = nil
}

// Notify shows a native notification, unless notifications are disabled or the icon is absent.
func (t *Tray) Notify(title, body string) {
	if t == nil || t.impl == nil || !t.opts.Notifications {
		return
	}
	t.impl.notify(title, body)
}

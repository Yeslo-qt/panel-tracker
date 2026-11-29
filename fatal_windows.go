//go:build windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// showFatalError makes a start-up failure visible. A Wails GUI build has no console, so without
// this a fatal error (bad .env, database down) looks like "the program does nothing".
func showFatalError(msg string) {
	text := msg + "\n\nЖурнал: " + logPathHint()
	title := "Panel Tracker"

	user32 := syscall.NewLazyDLL("user32.dll")
	messageBox := user32.NewProc("MessageBoxW")
	textPtr, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	const mbIconError = 0x10
	_, _, _ = messageBox.Call(0, uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)), mbIconError)
}

// logPathHint guesses the log file the user should open. The real path comes from the config,
// but a failure during config.Load happens before that value exists.
func logPathHint() string {
	root := os.Getenv("PT_ROOT")
	if root == "" {
		if home, err := os.UserHomeDir(); err == nil {
			root = filepath.Join(home, "PanelTracker")
		}
	}
	if root == "" {
		return "logs\\panel-tracker.log"
	}
	return filepath.Join(root, "logs", "panel-tracker.log")
}

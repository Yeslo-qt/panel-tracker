package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"panel-tracker/internal/logging"
)

// maxLogTailBytes bounds GetRecentLogs so a multi-megabyte file never crosses the IPC boundary.
const maxLogTailBytes = 256 << 10

// OpenLogsFolder opens the fixed log directory in the OS file manager. The path comes from the
// configuration, never from JavaScript, so the UI cannot use this method to browse the disk.
func (a *App) OpenLogsFolder() error {
	if a.cfg == nil || strings.TrimSpace(a.cfg.LogDir) == "" {
		return errors.New("logging is not configured")
	}
	if err := os.MkdirAll(a.cfg.LogDir, 0o755); err != nil {
		return fmt.Errorf("create log folder: %w", err)
	}
	return openWithDefaultApp(a.cfg.LogDir)
}

// GetRecentLogs returns the last lines of the current log file for the diagnostics view. Only the
// configured file is read (no path argument), the size is capped and the result is redacted again
// as a second line of defence.
func (a *App) GetRecentLogs(lines int) (string, error) {
	if a.cfg == nil || strings.TrimSpace(a.cfg.LogFile) == "" {
		return "", errors.New("logging is not configured")
	}
	if lines <= 0 {
		lines = 200
	}
	if lines > 2000 {
		lines = 2000
	}

	f, err := os.Open(a.cfg.LogFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("open log file: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat log file: %w", err)
	}
	if info.Size() > maxLogTailBytes {
		if _, err := f.Seek(-maxLogTailBytes, io.SeekEnd); err != nil {
			return "", fmt.Errorf("seek log file: %w", err)
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxLogTailBytes))
	if err != nil {
		return "", fmt.Errorf("read log file: %w", err)
	}

	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	all := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return logging.RedactText(strings.Join(all, "\n")), nil
}

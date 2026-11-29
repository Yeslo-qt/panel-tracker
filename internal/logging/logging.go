// Package logging builds the application logger: a human-readable console stream for `wails dev`
// and a rotating JSON file next to the project data. Every handler is wrapped in a redactor, so a
// password, token or database URL can never reach the console or the log file by accident.
package logging

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/natefinch/lumberjack.v2"
)

// FileName is the current log file inside the log directory.
const FileName = "panel-tracker.log"

// Format is the console representation; the file is always JSON so it can be parsed by tools.
type Format string

const (
	FormatText Format = "text"
	FormatJSON Format = "json"
)

// Options configure the logger. Zero values fall back to the documented defaults.
type Options struct {
	Dir        string    // directory of the rotating log file (required)
	Level      string    // debug | info | warn | error (default info)
	Format     Format    // console format: text | json (default text)
	MaxSizeMB  int       // rotate after this size (default 10)
	MaxBackups int       // rotated files to keep (default 5)
	MaxAgeDays int       // delete rotated files older than this (default 30)
	Compress   bool      // gzip rotated files
	Console    io.Writer // default os.Stderr
}

// Setup returns a logger that writes to the console and to a rotating file. Close the returned
// closer on shutdown so the file is released.
func Setup(opts Options) (*slog.Logger, io.Closer, error) {
	level, err := ParseLevel(opts.Level)
	if err != nil {
		return nil, nil, err
	}
	format, err := ParseFormat(string(opts.Format))
	if err != nil {
		return nil, nil, err
	}
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, nil, errors.New("log directory is empty")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create log directory %s: %w", dir, err)
	}

	file := &lumberjack.Logger{
		Filename:   filepath.Join(dir, FileName),
		MaxSize:    positive(opts.MaxSizeMB, 10),
		MaxBackups: positive(opts.MaxBackups, 5),
		MaxAge:     positive(opts.MaxAgeDays, 30),
		Compress:   opts.Compress,
		LocalTime:  true,
	}
	console := opts.Console
	if console == nil {
		console = os.Stderr
	}
	handlers := []slog.Handler{
		newHandler(console, format, level),
		newHandler(file, FormatJSON, level), // the file is meant for tools, not for reading by eye
	}
	logger := slog.New(newRedactHandler(multiHandler{handlers: handlers}))
	return logger, file, nil
}

// ParseLevel maps PT_LOG_LEVEL to a slog level.
func ParseLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info":
		return slog.LevelInfo, nil
	case "debug":
		return slog.LevelDebug, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("unknown log level %q (use debug, info, warn or error)", raw)
	}
}

// ParseFormat maps PT_LOG_FORMAT to a console format.
func ParseFormat(raw string) (Format, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(FormatText):
		return FormatText, nil
	case string(FormatJSON):
		return FormatJSON, nil
	default:
		return "", fmt.Errorf("unknown log format %q (use text or json)", raw)
	}
}

func newHandler(w io.Writer, format Format, level slog.Level) slog.Handler {
	opts := &slog.HandlerOptions{Level: level, AddSource: level <= slog.LevelDebug}
	if format == FormatJSON {
		return slog.NewJSONHandler(w, opts)
	}
	return slog.NewTextHandler(w, opts)
}

func positive(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// multiHandler fans one record out to several handlers with independent formats and levels.
type multiHandler struct{ handlers []slog.Handler }

func (m multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range m.handlers {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (m multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range m.handlers {
		if !h.Enabled(ctx, r.Level) {
			continue
		}
		if err := h.Handle(ctx, r.Clone()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	handlers := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		handlers[i] = h.WithAttrs(attrs)
	}
	return multiHandler{handlers: handlers}
}

func (m multiHandler) WithGroup(name string) slog.Handler {
	handlers := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		handlers[i] = h.WithGroup(name)
	}
	return multiHandler{handlers: handlers}
}

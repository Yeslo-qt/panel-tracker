// Package config builds runtime settings from defaults, an optional .env file and PT_* variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"panel-tracker/internal/compare"
	"panel-tracker/internal/core"
	"panel-tracker/internal/mail"
)

type Config struct {
	// Files
	RootDir      string
	InboxDir     string
	TrashDir     string
	StatusDirs   map[core.Status]string
	Extensions   map[string]struct{}
	PanelPattern *regexp.Regexp // one capture group = panel number
	Debounce     time.Duration
	ImportMode   string        // auto | always | never
	RescanEvery  time.Duration // 0 = never

	// Database
	DatabaseURL string
	DBMaxConns  int

	// Behaviour
	InstanceID        string
	UserName          string
	StrictTransitions bool
	FileWorker        bool   // run the outbox worker in this process
	RollbackOnFailure bool   // PT_FS_FAILURE_POLICY=rollback
	DriftPolicy       string // report | correct | off
	WebhookURL        string
	WebhookSecret     string
	TeklaURL          string // empty = Tekla integration disabled

	Compare        compare.Limits
	MaxAttachBytes int64

	// Workflow connectors (see workflow.go)
	NodeName         string // this machine; drop-folder jobs are pinned to it
	Mail             mail.Config
	SentRequiresMail bool // a plain status change to sent_to_client is refused: use Send to Client
	DropFolders      []DropFolder
	IntakePoll       time.Duration
	IntakeSettle     time.Duration

	// Observability (see internal/logging)
	LogLevel      string // debug | info | warn | error
	LogFormat     string // text | json (console); the file is always JSON
	LogDir        string
	LogFile       string
	LogMaxMB      int
	LogBackups    int
	LogMaxAgeDays int

	// Windows tray and native notifications (see internal/tray)
	TrayEnabled          bool // show the notification-area icon
	MinimizeToTray       bool // the window close button hides the window instead of quitting
	NotificationsEnabled bool // native balloon notifications for key automation events
}

// Load reads an optional .env file (working directory, then the executable's directory; real
// environment variables always win) and then the PT_* variables. It does not require the
// database, so tools such as cmd/seed can use it; the application calls Validate.
func Load() (*Config, error) {
	loadDotEnv()

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home dir: %w", err)
	}
	root := getenv("PT_ROOT", filepath.Join(home, "PanelTracker"))

	trayEnabled, err := getenvBoolStrict("PT_TRAY_ENABLED", true)
	if err != nil {
		return nil, err
	}
	minimizeToTray, err := getenvBoolStrict("PT_MINIMIZE_TO_TRAY", true)
	if err != nil {
		return nil, err
	}
	notificationsEnabled, err := getenvBoolStrict("PT_NOTIFICATIONS_ENABLED", true)
	if err != nil {
		return nil, err
	}

	re, err := regexp.Compile(getenv("PT_PANEL_PATTERN", `(?i)^([A-Z]{1,3}\d{2,5})`))
	if err != nil {
		return nil, fmt.Errorf("PT_PANEL_PATTERN: %w", err)
	}
	if re.NumSubexp() < 1 {
		return nil, errors.New("PT_PANEL_PATTERN must contain a capture group with the panel number")
	}

	exts := make(map[string]struct{})
	for _, e := range strings.Split(getenv("PT_EXTENSIONS", ".pdf,.dwg,.dxf,.png,.jpg,.svg"), ",") {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			exts[e] = struct{}{}
		}
	}

	lim := compare.DefaultLimits()
	lim.MaxTextBytes = int64(getenvInt("PT_MAX_COMPARE_MB", 2, 1, 64)) << 20
	lim.MaxImageBytes = int64(getenvInt("PT_MAX_IMAGE_MB", 30, 1, 200)) << 20
	lim.MaxFiles = getenvInt("PT_MAX_COMPARE_FILES", 5000, 100, 100000)
	if raw := strings.TrimSpace(os.Getenv("PT_COMPARE_IGNORE")); raw != "" {
		lim.Ignore = compare.ParseNameSet(raw)
	}

	host, _ := os.Hostname()
	cfg := &Config{
		RootDir:      root,
		InboxDir:     filepath.Join(root, core.InboxFolder),
		TrashDir:     filepath.Join(root, core.TrashFolder),
		StatusDirs:   make(map[core.Status]string, len(core.AllStatuses)),
		Extensions:   exts,
		PanelPattern: re,
		Debounce:     750 * time.Millisecond,
		ImportMode:   strings.ToLower(getenv("PT_IMPORT_ON_START", "auto")),
		RescanEvery:  time.Duration(getenvInt("PT_RESCAN_SECONDS", 120, 0, 86400)) * time.Second,

		DatabaseURL: strings.TrimSpace(os.Getenv("PT_DATABASE_URL")),
		DBMaxConns:  getenvInt("PT_DB_MAX_CONNS", 10, 2, 100),

		InstanceID:        fmt.Sprintf("%s-%d", host, os.Getpid()),
		UserName:          resolveUser(),
		StrictTransitions: getenvBool("PT_STRICT_TRANSITIONS", false),
		FileWorker:        getenvBool("PT_FILE_WORKER", true),
		RollbackOnFailure: strings.ToLower(getenv("PT_FS_FAILURE_POLICY", "rollback")) == "rollback",
		DriftPolicy:       strings.ToLower(getenv("PT_DRIFT_POLICY", "report")),
		WebhookURL:        strings.TrimSpace(os.Getenv("PT_WEBHOOK_URL")),
		WebhookSecret:     os.Getenv("PT_WEBHOOK_SECRET"),
		TeklaURL:          strings.TrimSpace(os.Getenv("PT_TEKLA_URL")),

		Compare:        lim,
		MaxAttachBytes: int64(getenvInt("PT_MAX_ATTACH_MB", 100, 1, 2000)) << 20,

		LogLevel:      strings.ToLower(getenv("PT_LOG_LEVEL", "info")),
		LogFormat:     strings.ToLower(getenv("PT_LOG_FORMAT", "text")),
		LogDir:        filepath.Join(root, "logs"),
		LogMaxMB:      getenvInt("PT_LOG_MAX_MB", 10, 1, 1024),
		LogBackups:    getenvInt("PT_LOG_BACKUPS", 5, 1, 100),
		LogMaxAgeDays: getenvInt("PT_LOG_MAX_AGE_DAYS", 30, 1, 3650),

		TrayEnabled:          trayEnabled,
		MinimizeToTray:       minimizeToTray,
		NotificationsEnabled: notificationsEnabled,
	}
	cfg.LogFile = filepath.Join(cfg.LogDir, "panel-tracker.log")
	for _, st := range core.AllStatuses {
		cfg.StatusDirs[st] = filepath.Join(root, st.Folder())
	}
	if err := cfg.loadWorkflow(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Validate checks what the application (not the helper tools) needs.
func (c *Config) Validate() error {
	if c.DatabaseURL == "" {
		return errors.New("PT_DATABASE_URL is not set. Example: postgres://panel:panel@localhost:5432/paneltracker?sslmode=disable " +
			"(put it in a .env file next to the program or set it as an environment variable)")
	}
	switch c.ImportMode {
	case "auto", "always", "never":
	default:
		return fmt.Errorf("PT_IMPORT_ON_START must be auto, always or never, got %q", c.ImportMode)
	}
	switch c.DriftPolicy {
	case "report", "correct", "off":
	default:
		return fmt.Errorf("PT_DRIFT_POLICY must be report, correct or off, got %q", c.DriftPolicy)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("PT_LOG_LEVEL must be debug, info, warn or error, got %q", c.LogLevel)
	}
	switch c.LogFormat {
	case "text", "json":
	default:
		return fmt.Errorf("PT_LOG_FORMAT must be text or json, got %q", c.LogFormat)
	}
	// Balloons and the hide-to-tray behaviour both need the icon; without it the user would
	// have no way to bring the window back, so refuse such a configuration at start-up.
	if c.NotificationsEnabled && !c.TrayEnabled {
		return errors.New("PT_NOTIFICATIONS_ENABLED requires PT_TRAY_ENABLED: notifications are shown by the tray icon")
	}
	if c.MinimizeToTray && !c.TrayEnabled {
		return errors.New("PT_MINIMIZE_TO_TRAY requires PT_TRAY_ENABLED")
	}
	return nil
}

// EnsureDirs creates the root, inbox, trash, status folders and the log directory.
func (c *Config) EnsureDirs() error {
	dirs := []string{c.RootDir, c.InboxDir, c.TrashDir, c.LogDir}
	for _, d := range c.StatusDirs {
		dirs = append(dirs, d)
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", d, err)
		}
	}
	return nil
}

// loadDotEnv reads KEY=VALUE lines from .env files. Variables that are already set are kept.
func loadDotEnv() {
	paths := []string{".env"}
	if exe, err := os.Executable(); err == nil {
		paths = append(paths, filepath.Join(filepath.Dir(exe), ".env"))
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		text := strings.TrimPrefix(string(data), "\ufeff")
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if _, set := os.LookupEnv(k); !set && k != "" {
				_ = os.Setenv(k, v)
			}
		}
	}
}

func getenv(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func getenvBool(key string, def bool) bool {
	v, err := getenvBoolStrict(key, def)
	if err != nil {
		return def // legacy flags keep their permissive behaviour
	}
	return v
}

// getenvBoolStrict parses a user-facing boolean and reports typos instead of silently falling
// back to the default. Used by settings whose default is non-obvious (the tray is on by default).
func getenvBoolStrict(key string, def bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "":
		return def, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return def, fmt.Errorf("%s must be true or false, got %q", key, os.Getenv(key))
}

// getenvInt returns def when the variable is unset, not a number or outside [lo, hi].
func getenvInt(key string, def, lo, hi int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return def
	}
	return n
}

func resolveUser() string {
	if v := strings.TrimSpace(os.Getenv("PT_USER")); v != "" {
		return v
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		name := u.Username
		if i := strings.LastIndexByte(name, '\\'); i >= 0 { // DOMAIN\user on Windows
			name = name[i+1:]
		}
		return name
	}
	return "unknown"
}

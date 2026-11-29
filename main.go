package main

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"panel-tracker/internal/app"
	"panel-tracker/internal/compare"
	"panel-tracker/internal/config"
	"panel-tracker/internal/core"
	"panel-tracker/internal/hooks"
	"panel-tracker/internal/intake"
	"panel-tracker/internal/logging"
	"panel-tracker/internal/mail"
	"panel-tracker/internal/secrets"
	"panel-tracker/internal/storage/postgres"
	"panel-tracker/internal/tekla"
	"panel-tracker/internal/tray"
	"panel-tracker/internal/watcher"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	if err := run(); err != nil {
		slog.Error("panel tracker failed", "err", err)
		showFatalError("Panel Tracker не запустился.\n\n" + logging.RedactText(err.Error()))
		os.Exit(1)
	}
}

// run is the composition root: all wiring lives here, nothing else constructs dependencies.
func run() error {
	if generatingBindings {
		// Wails starts this binary once to read the methods of App. Nothing is executed, so an
		// empty App is enough and the build works without PostgreSQL (CI, fresh checkouts).
		a, rt := app.New(app.Deps{})
		return wails.Run(appOptions(a, rt, nil, nil))
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log, closeLogs, err := logging.Setup(logging.Options{
		Dir:        cfg.LogDir,
		Level:      cfg.LogLevel,
		Format:     logging.Format(cfg.LogFormat),
		MaxSizeMB:  cfg.LogMaxMB,
		MaxBackups: cfg.LogBackups,
		MaxAgeDays: cfg.LogMaxAgeDays,
		Compress:   true,
	})
	if err != nil {
		return fmt.Errorf("configure logging: %w", err)
	}
	defer func() { _ = closeLogs.Close() }()
	slog.SetDefault(log)
	defer log.Info("panel tracker stopped")
	log.Info("panel tracker starting",
		"root", cfg.RootDir, "user", cfg.UserName,
		"log_file", cfg.LogFile, "log_level", cfg.LogLevel, "log_format", cfg.LogFormat,
	)

	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	// PostgreSQL is the single source of truth; Open also applies pending migrations.
	store, err := postgres.Open(context.Background(), cfg.DatabaseURL, cfg.DBMaxConns, log)
	if err != nil {
		return err
	}
	defer store.Close()

	watch, err := watcher.New(watcher.Options{
		InboxDir:       cfg.InboxDir,
		StatusDirs:     cfg.StatusDirs,
		Extensions:     cfg.Extensions,
		PanelPattern:   cfg.PanelPattern,
		Debounce:       cfg.Debounce,
		TrashDir:       cfg.TrashDir,
		MaxAttachBytes: cfg.MaxAttachBytes,
		ImportMode:     cfg.ImportMode,
		RescanEvery:    cfg.RescanEvery,
	}, log)
	if err != nil {
		return err
	}

	var bridge core.TeklaBridge = tekla.NewUnavailable()
	if cfg.TeklaURL != "" {
		bridge = tekla.NewHTTPBridge(cfg.TeklaURL, log)
	}

	// Secrets are resolved before the mail connector is built: an explicitly configured value
	// (environment or .env) wins, otherwise the Windows Credential Manager is consulted.
	secretStore := secrets.Open()
	cfg.Mail.SMTP.Password = resolveSecret(secretStore, secrets.SMTPPassword, cfg.Mail.SMTP.Password, log)
	cfg.Mail.Graph.ClientSecret = resolveSecret(secretStore, secrets.GraphClientSecret, cfg.Mail.Graph.ClientSecret, log)

	sender, err := mail.New(cfg.Mail)
	if err != nil {
		return err
	}

	svc := core.NewService(core.Deps{
		UoW: store, Panels: store, History: store, Router: watch, Tekla: bridge,
		Machine: core.NewMachine(cfg.StrictTransitions), Log: log,
		Sender: sender, Dispatches: store, SentRequiresMail: cfg.SentRequiresMail,
	})
	auto := core.NewAutomation(core.AutomationConfig{
		Node:        cfg.NodeName,
		WorkerID:    cfg.InstanceID,
		Rollback:    cfg.RollbackOnFailure,
		DriftPolicy: cfg.DriftPolicy,
	}, store, store, store, watch, hooks.NewWebhook(cfg.WebhookURL, cfg.WebhookSecret), log)
	auto.SetSender(sender)
	if cfg.FileWorker {
		svc.SetWake(auto.Wake)
	}

	// Drop folders (network share, Nextcloud, Yandex Disk …): this machine reports arrivals to the
	// database; the job that takes the file in is pinned to this machine because only it sees the path.
	var workers []app.Worker
	if len(cfg.DropFolders) > 0 {
		sources := make([]intake.Source, 0, len(cfg.DropFolders))
		for _, d := range cfg.DropFolders {
			sources = append(sources, intake.Source{Name: d.Name, Path: d.Path, Target: d.Target, Mode: d.Mode, Create: d.Create})
		}
		workers = append(workers, intake.New(sources, intake.Options{
			Node: cfg.NodeName, Poll: cfg.IntakePoll, Settle: cfg.IntakeSettle,
			Pattern: cfg.PanelPattern, Extensions: cfg.Extensions,
		}, svc, log))
	}

	cmp := compare.NewRegistry(cfg.Compare)
	a, rt := app.New(app.Deps{Cfg: cfg, Svc: svc, Auto: auto, Watch: watch, Compare: cmp, Events: store, Workers: workers, Secrets: secretStore, Log: log})

	// The icon is a view of this process only: its callbacks go straight back into the runtime.
	// Start never fails the application; a no-op tray keeps close-to-quit behaviour correct.
	t := tray.Start(tray.Options{
		Enabled:       cfg.TrayEnabled,
		Notifications: cfg.NotificationsEnabled,
		Tooltip:       "Panel Tracker",
		Log:           log,
		Actions: tray.Actions{
			Open: rt.ShowWindow,
			OpenLogs: func() {
				if err := a.OpenLogsFolder(); err != nil {
					log.Warn("open logs folder from tray", "op", "tray", "err", err)
				}
			},
			Quit:    rt.Quit,
			Summary: rt.TraySummary,
		},
	})
	defer t.Stop()
	rt.AttachTray(t)

	return wails.Run(appOptions(a, rt, watch, cmp))
}

// resolveSecret applies the documented priority and logs only the name and the origin, never the
// value. A broken credential store must not stop the application.
func resolveSecret(st secrets.Store, name, configured string, log *slog.Logger) string {
	v, src, err := secrets.Resolve(st, name, configured)
	if err != nil {
		log.Warn("cannot read secret from the credential store", "name", name, "err", err)
		return configured
	}
	if v != "" {
		log.Info("secret resolved", "name", name, "source", string(src))
	}
	return v
}

func appOptions(a *app.App, rt *app.Runtime, watch *watcher.Service, cmp *compare.Registry) *options.App {
	return &options.App{
		Title:     "Panel Tracker",
		Width:     1440,
		Height:    900,
		MinWidth:  1024,
		MinHeight: 640,
		AssetServer: &assetserver.Options{
			Assets:     assets,
			Middleware: app.AssetMiddleware(watch, cmp),
		},
		BackgroundColour: &options.RGBA{R: 15, G: 23, B: 42, A: 1},
		OnStartup:        rt.Startup,
		OnDomReady:       rt.DomReady,
		OnShutdown:       rt.Shutdown,
		OnBeforeClose:    rt.BeforeClose,
		Bind:             []interface{}{a},
	}
}

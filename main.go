package main

import (
	"context"
	"embed"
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
	"panel-tracker/internal/mail"
	"panel-tracker/internal/storage/postgres"
	"panel-tracker/internal/tekla"
	"panel-tracker/internal/watcher"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	if err := run(); err != nil {
		slog.Error("panel tracker failed", "err", err)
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

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load()
	if err != nil {
		return err
	}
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
		bridge = tekla.NewHTTPBridge(cfg.TeklaURL)
	}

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
	a, rt := app.New(app.Deps{Cfg: cfg, Svc: svc, Auto: auto, Watch: watch, Compare: cmp, Events: store, Workers: workers, Log: log})
	return wails.Run(appOptions(a, rt, watch, cmp))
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
		Bind:             []interface{}{a},
	}
}

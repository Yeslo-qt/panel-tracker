// Package app is the Wails IPC layer: the exported methods of App are callable from JavaScript, and
// database events are forwarded to the frontend. Business rules live in internal/core.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"panel-tracker/internal/compare"
	"panel-tracker/internal/config"
	"panel-tracker/internal/core"
	"panel-tracker/internal/notify"
	"panel-tracker/internal/secrets"
	"panel-tracker/internal/tray"
	"panel-tracker/internal/watcher"
)

var errNoFile = errors.New("no drawing file on disk")

// EventSource streams the PostgreSQL NOTIFY events (implemented by storage/postgres.Store).
type EventSource interface {
	Listen(ctx context.Context, out chan<- core.Event)
}

// Worker is a background task that lives as long as the application (for example the drop-folder intake).
type Worker interface {
	Name() string
	Run(ctx context.Context) error
}

// Deps are the collaborators of App.
type Deps struct {
	Cfg     *config.Config
	Svc     *core.Service
	Auto    *core.Automation
	Watch   *watcher.Service
	Compare *compare.Registry
	Events  EventSource
	Workers []Worker
	Secrets secrets.Store
	Log     *slog.Logger
}

// App is bound to the frontend. Only its exported methods are visible to JavaScript.
type App struct {
	cfg     *config.Config
	svc     *core.Service
	auto    *core.Automation
	watch   *watcher.Service
	cmp     *compare.Registry
	events  EventSource
	workers []Worker
	secrets secrets.Store
	log     *slog.Logger

	ctx       context.Context // Wails runtime context (required by EventsEmit, dialogs and the tray)
	runCtx    context.Context // background work; cancelled on shutdown
	cancel    context.CancelFunc
	startOnce sync.Once
	wg        sync.WaitGroup

	tray       *tray.Tray
	quitting   atomic.Bool // set by an explicit exit so OnBeforeClose does not hide the window
	trayHidden atomic.Bool // used to show the "minimised to tray" hint once
}

// Runtime carries the Wails lifecycle hooks. It is deliberately NOT bound to the frontend.
type Runtime struct{ a *App }

// New returns the bound App and the lifecycle hooks for options.App.
func New(d Deps) (*App, *Runtime) {
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	a := &App{cfg: d.Cfg, svc: d.Svc, auto: d.Auto, watch: d.Watch, cmp: d.Compare, events: d.Events, workers: d.Workers, secrets: d.Secrets, log: log}
	return a, &Runtime{a: a}
}

// Startup only prepares contexts. Background work starts in DomReady so the frontend is already
// subscribed to the events and nothing emitted at start-up is lost.
func (r *Runtime) Startup(ctx context.Context) {
	r.a.ctx = ctx
	r.a.runCtx, r.a.cancel = context.WithCancel(context.Background())
}

// DomReady may fire again on a dev-server reload; startOnce keeps the workers single.
func (r *Runtime) DomReady(_ context.Context) {
	a := r.a
	a.startOnce.Do(func() {
		events := make(chan core.Event, 256)
		a.spawn("file watcher", func() {
			if err := a.watch.Run(a.runCtx, a.svc); err != nil {
				a.log.Error("file watcher stopped", "op", "worker", "worker", "watcher", "err", err)
			}
		})
		a.spawn("watcher events", a.pumpWatcherEvents)
		a.spawn("postgres listener", func() { a.events.Listen(a.runCtx, events) })
		a.spawn("panel events", func() { a.pumpPanelEvents(events) })
		if a.cfg.FileWorker {
			a.spawn("automation worker", func() {
				if err := a.auto.Run(a.runCtx); err != nil {
					a.log.Error("automation worker stopped", "op", "worker", "worker", "automation", "err", err)
				}
			})
		}
		for _, w := range a.workers {
			a.spawn(w.Name(), func() {
				if err := w.Run(a.runCtx); err != nil {
					a.log.Error("worker stopped", "op", "worker", "worker", w.Name(), "err", err)
				}
			})
		}
		a.log.Info("background workers started", "op", "startup", "drop_folder_workers", len(a.workers))
	})
}

func (r *Runtime) Shutdown(_ context.Context) {
	a := r.a
	a.log.Info("application shutting down", "op", "shutdown")
	if a.cancel != nil {
		a.cancel()
	}
	a.wg.Wait()
	a.log.Info("application stopped", "op", "shutdown")
}

func (a *App) spawn(name string, fn func()) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		a.log.Debug("worker started", "worker", name, "op", "worker_start")
		fn()
		a.log.Debug("worker finished", "worker", name, "op", "worker_stop")
	}()
}

// pumpWatcherEvents forwards file-system notices (duplicate prints, errors) to the frontend.
func (a *App) pumpWatcherEvents() {
	for {
		select {
		case <-a.runCtx.Done():
			return
		case ev, ok := <-a.watch.Events():
			if !ok {
				return
			}
			wruntime.EventsEmit(a.ctx, "watcher:event", ev)
			if m, ok := notify.FromWatcher(ev); ok {
				a.notifyMessage(m, ev.PanelID)
			}
		}
	}
}

// pumpPanelEvents is the bridge from PostgreSQL to the UI: every committed change of any client
// arrives here via LISTEN/NOTIFY and is re-emitted as the Wails event "panel:event". A status
// change or a resync also wakes the local worker, which may hold the job another client queued.
func (a *App) pumpPanelEvents(events <-chan core.Event) {
	for {
		select {
		case <-a.runCtx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			wruntime.EventsEmit(a.ctx, "panel:event", ev)
			if m, ok := notify.FromPanel(ev); ok {
				a.notifyMessage(m, ev.PanelID)
			}
			if a.cfg.FileWorker && (ev.Kind == core.EventStatusChanged || ev.Kind == core.EventResync) {
				a.auto.Wake()
			}
		}
	}
}

func (a *App) timeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(a.runCtx, d)
}

// PanelView is the grid DTO.
type PanelView struct {
	ID        string `json:"id"`
	Project   string `json:"project"`
	Title     string `json:"title"`
	Note      string `json:"note"`
	Manual    bool   `json:"manual"`
	Status    string `json:"status"`
	Version   int64  `json:"version"`
	FSState   string `json:"fsState"`
	FSError   string `json:"fsError"`
	Dispatch  string `json:"dispatch"` // state of the latest unfinished e-mail: queued, sending, unconfirmed, failed
	UpdatedBy string `json:"updatedBy"`
	UpdatedAt int64  `json:"updatedAt"` // unix ms
	Files     int    `json:"files"`
}

func (a *App) viewOf(p core.Panel) PanelView {
	return PanelView{
		ID: p.ID, Project: p.Project, Title: p.Title, Note: p.Note, Manual: p.Manual,
		Status: string(p.Status), Version: p.Version, FSState: string(p.FSState), FSError: p.FSError,
		UpdatedBy: p.UpdatedBy, UpdatedAt: p.UpdatedAt.UnixMilli(), Files: a.watch.FileCount(p.ID),
	}
}

func (a *App) CurrentUser() string { return a.cfg.UserName }

func (a *App) ListPanels(search string, statuses []string) ([]PanelView, error) {
	f := core.PanelFilter{Search: search}
	for _, raw := range statuses {
		st, err := core.ParseStatus(raw)
		if err != nil {
			return nil, err
		}
		f.Statuses = append(f.Statuses, st)
	}
	ctx, cancel := a.timeout(10 * time.Second)
	defer cancel()

	panels, err := a.svc.ListPanels(ctx, f)
	if err != nil {
		return nil, err
	}
	states, err := a.svc.OpenDispatchStates(ctx)
	if err != nil {
		a.log.Warn("read dispatch states", "err", err)
	}
	out := make([]PanelView, 0, len(panels))
	for _, p := range panels {
		v := a.viewOf(p)
		v.Dispatch = string(states[p.ID])
		out = append(out, v)
	}
	return out, nil
}

func (a *App) GetProgress() (core.Progress, error) {
	ctx, cancel := a.timeout(10 * time.Second)
	defer cancel()
	return a.svc.Progress(ctx)
}

func (a *App) ChangeStatus(ids []string, status string) (core.ChangeResult, error) {
	st, err := core.ParseStatus(status)
	if err != nil {
		return core.ChangeResult{}, err
	}
	ctx, cancel := a.timeout(60 * time.Second)
	defer cancel()
	return a.svc.ChangeStatus(ctx, ids, st, a.cfg.UserName)
}

// RetryFileSync re-queues the file move of panels whose files are not in place.
func (a *App) RetryFileSync(ids []string) (int, error) {
	ctx, cancel := a.timeout(30 * time.Second)
	defer cancel()
	return a.svc.RetryFileSync(ctx, ids, a.cfg.UserName)
}

// ── Own panels (tasks) ──

// CreateResult is returned by CreatePanel; Warning is a non-fatal hint for the UI.
type CreateResult struct {
	Panel   PanelView `json:"panel"`
	Warning string    `json:"warning,omitempty"`
}

func (a *App) CreatePanel(id, title, note, status string) (CreateResult, error) {
	st, err := core.ParseStatus(status)
	if err != nil {
		return CreateResult{}, err
	}
	ctx, cancel := a.timeout(10 * time.Second)
	defer cancel()
	p, err := a.svc.CreatePanel(ctx, id, title, note, st, a.cfg.UserName)
	if err != nil {
		return CreateResult{}, err
	}
	res := CreateResult{Panel: a.viewOf(p)}
	if !a.tracksFiles(p.ID) {
		res.Warning = fmt.Sprintf("%s does not match the drawing-file name pattern, so drawings cannot be linked to it by file name. It works as a task-only panel.", p.ID)
	}
	return res, nil
}

// tracksFiles reports whether a file named "<id>.ext" would be recognised by the watcher.
func (a *App) tracksFiles(id string) bool {
	m := a.cfg.PanelPattern.FindStringSubmatch(id + ".pdf")
	return len(m) >= 2 && strings.EqualFold(m[1], id)
}

func (a *App) UpdatePanel(id, title, note string) (PanelView, error) {
	ctx, cancel := a.timeout(10 * time.Second)
	defer cancel()
	p, err := a.svc.UpdatePanel(ctx, id, title, note, a.cfg.UserName)
	if err != nil {
		return PanelView{}, err
	}
	return a.viewOf(p), nil
}

// DeletePanels removes panels (files go to 99_Trash in the background). Locked / Hold panels are only
// removed when includeLocked is true; the UI asks the user for a second confirmation first.
func (a *App) DeletePanels(ids []string, includeLocked bool) (core.DeleteResult, error) {
	ctx, cancel := a.timeout(60 * time.Second)
	defer cancel()
	return a.svc.DeletePanels(ctx, ids, includeLocked, a.cfg.UserName)
}

// OpenPanelFile opens the panel's first drawing in the OS default viewer (double-click).
func (a *App) OpenPanelFile(panelID string) error {
	id := strings.ToUpper(strings.TrimSpace(panelID))
	files := a.watch.Files(id)
	if len(files) == 0 {
		return fmt.Errorf("panel %s: %w", id, errNoFile)
	}
	if err := openWithDefaultApp(files[0]); err != nil {
		return err
	}
	ctx, cancel := a.timeout(5 * time.Second)
	defer cancel()
	_ = a.svc.RecordEvent(ctx, core.ActionFileOpened, id, a.cfg.UserName, files[0])
	return nil
}

func (a *App) GetHistory(limit int, panelID string) ([]core.HistoryEntry, error) {
	ctx, cancel := a.timeout(10 * time.Second)
	defer cancel()
	return a.svc.History(ctx, limit, panelID)
}

func (a *App) GetDailyStats(day string) ([]core.DailyStat, error) {
	ctx, cancel := a.timeout(10 * time.Second)
	defer cancel()
	return a.svc.DailyStats(ctx, day)
}

// ── Compare (read-only) ──

func (a *App) GetCompareLimits() compare.LimitsView { return a.cmp.View() }

// PickCompareFile opens a native file dialog. Returns null when the user cancels.
func (a *App) PickCompareFile() (*compare.Handle, error) {
	path, err := wruntime.OpenFileDialog(a.ctx, wruntime.OpenDialogOptions{Title: "Choose a file to compare"})
	return a.registerPicked(path, err)
}

// PickCompareFolder opens a native folder dialog. Returns null when the user cancels.
func (a *App) PickCompareFolder() (*compare.Handle, error) {
	path, err := wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{Title: "Choose a folder / project to compare"})
	return a.registerPicked(path, err)
}

func (a *App) registerPicked(path string, err error) (*compare.Handle, error) {
	if err != nil {
		return nil, err
	}
	if path == "" {
		return nil, nil
	}
	h, err := a.cmp.Register(path)
	if err != nil {
		return nil, err
	}
	return &h, nil
}

// PickAttachFile opens a native file dialog so the user chooses what goes into a panel.
// Returns null when the user cancels.
func (a *App) PickAttachFile() (*compare.Handle, error) {
	path, err := wruntime.OpenFileDialog(a.ctx, wruntime.OpenDialogOptions{Title: "Choose a file to put into the panel"})
	return a.registerPicked(path, err)
}

// AttachFile copies the file picked with PickAttachFile into the panel's folder. The original stays untouched.
// The UI passes only the opaque handle id, never a path.
func (a *App) AttachFile(panelID, handleID string) (string, error) {
	path, err := a.cmp.FilePath(handleID)
	if err != nil {
		return "", err
	}
	ctx, cancel := a.timeout(120 * time.Second)
	defer cancel()
	name, err := a.svc.AttachFile(ctx, panelID, path, a.cfg.UserName)
	if err == nil {
		a.cmp.Release(handleID)
	}
	return name, err
}

// ReleaseCompare forgets a picked file or folder.
func (a *App) ReleaseCompare(id string) { a.cmp.Release(id) }

// CompareFolders diffs two picked folders.
func (a *App) CompareFolders(aID, bID string) (compare.FolderDiff, error) {
	ctx, cancel := a.timeout(120 * time.Second)
	defer cancel()
	return a.cmp.Diff(ctx, aID, bID)
}

// ReadCompareText returns a picked file (rel == "") or a file inside a picked folder as text.
func (a *App) ReadCompareText(id, rel string) (compare.TextContent, error) {
	return a.cmp.ReadText(id, rel)
}

// ── Tekla ──

// TeklaSync mode: "write" (fill empty) or "update" (overwrite).
func (a *App) TeklaSync(mode string, ids []string) (int, error) {
	ctx, cancel := a.timeout(60 * time.Second)
	defer cancel()
	return a.svc.TeklaSync(ctx, core.TeklaSyncMode(mode), ids, a.cfg.UserName)
}

func (a *App) TeklaClear(ids []string) (int, error) {
	ctx, cancel := a.timeout(60 * time.Second)
	defer cancel()
	return a.svc.TeklaClear(ctx, ids, a.cfg.UserName)
}

// TeklaReadGroups returns panel numbers currently selected in the Tekla model.
func (a *App) TeklaReadGroups() ([]string, error) {
	ctx, cancel := a.timeout(30 * time.Second)
	defer cancel()
	return a.svc.TeklaReadGroups(ctx)
}

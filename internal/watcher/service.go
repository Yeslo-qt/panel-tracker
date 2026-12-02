// Package watcher keeps an in-memory index of drawing files, detects duplicate prints in
// the Inbox in real time and routes files into status folders (implements core.FileRouter).
package watcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"panel-tracker/internal/core"
)

const (
	actorWatcher = "watcher"
	actorImport  = "import"
	maxRetries   = 20 // polls for files that are still empty (printer is writing)
)

type EventType string

const (
	EventDuplicate  EventType = "duplicate_print"
	EventRegistered EventType = "panel_registered"
	EventError      EventType = "error"
)

// Event is pushed to the UI.
type Event struct {
	Type      EventType `json:"type"`
	PanelID   string    `json:"panelId"`
	Path      string    `json:"path"`
	Existing  []string  `json:"existing,omitempty"`
	Identical bool      `json:"identical"`
	Message   string    `json:"message"`
}

// Registrar is implemented by core.Service; passed to Run to break the construction cycle
// (core.Service needs the watcher as FileRouter, the watcher needs core.Service as Registrar).
type Registrar interface {
	EnsurePanel(ctx context.Context, panelID string, status core.Status, actor string) (core.Panel, bool, error)
	RecordEvent(ctx context.Context, action, panelID, actor, details string) error
	HasPanels(ctx context.Context) (bool, error)
}

type Options struct {
	InboxDir       string
	StatusDirs     map[core.Status]string
	Extensions     map[string]struct{}
	PanelPattern   *regexp.Regexp
	Debounce       time.Duration
	TrashDir       string        // receives files of deleted panels; never watched
	MaxAttachBytes int64         // largest file a user may attach by hand (0 = unlimited)
	ImportMode     string        // empty database + existing folders: "auto" (default) | "always" | "never"
	RescanEvery    time.Duration // rebuild the file index from disk now and then (network shares miss events); 0 = never
}

type Service struct {
	opts    Options
	log     *slog.Logger
	fsw     *fsnotify.Watcher
	idx     *index
	events  chan Event
	settled chan string // paths whose debounce timer fired; consumed only by the Run loop
	led     *ledger     // paths the app itself is moving right now (echo suppression)
	locks   keyedMutex  // one file operation per panel at a time
}

// New creates the watcher, subscribes to all folders and builds the initial file index.
// Only status folders are indexed: a file sitting in the Inbox is a *candidate*, not an accepted drawing.
func New(opts Options, log *slog.Logger) (*Service, error) {
	if opts.InboxDir == "" || opts.PanelPattern == nil {
		return nil, errors.New("watcher: InboxDir and PanelPattern are required")
	}
	if opts.Debounce <= 0 {
		opts.Debounce = 750 * time.Millisecond
	}
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}
	s := &Service{
		opts: opts, log: log, fsw: fsw, idx: newIndex(), led: newLedger(),
		events: make(chan Event, 64), settled: make(chan string, 256),
	}
	for _, dir := range s.watchedDirs() {
		if err := fsw.Add(dir); err != nil {
			_ = fsw.Close()
			return nil, fmt.Errorf("watch %s: %w", dir, err)
		}
		if s.isInbox(dir) {
			continue
		}
		for _, p := range s.scanDir(dir) {
			if id, ok := s.parsePanelID(p); ok {
				s.idx.add(id, p)
			}
		}
	}
	s.log.Info("file watcher ready",
		"worker", "watcher", "op", "watch_start", "folders", len(s.watchedDirs()), "rescan", s.opts.RescanEvery)
	return s, nil
}

func (s *Service) Events() <-chan Event { return s.events }

// Files returns existing drawing files of a panel (sorted).
func (s *Service) Files(panelID string) []string {
	var out []string
	for _, p := range s.idx.paths(panelID) {
		// Lstat, not Stat: a drawing replaced by a symlink after indexing must not be
		// served or opened, because the link may point outside the project root.
		if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	return out
}

// FileCount is a cheap (no disk access) count for list views.
func (s *Service) FileCount(panelID string) int { return s.idx.count(panelID) }

// RouteToStatus implements core.FileRouter.
func (s *Service) RouteToStatus(ctx context.Context, panelID string, to core.Status) ([]core.FileMove, error) {
	defer s.locks.lock(panelID)()
	dstDir, ok := s.opts.StatusDirs[to]
	if !ok {
		s.log.Error("route files: no folder for the status",
			"op", "route_files", "worker", "watcher", "panel_number", panelID, "status_to", string(to))
		return nil, fmt.Errorf("no folder configured for status %q", to)
	}
	var (
		moves []core.FileMove
		errs  []error
	)
	for _, p := range s.idx.paths(panelID) {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if samePath(filepath.Dir(p), dstDir) {
			continue
		}
		s.led.mark(p, filepath.Join(dstDir, filepath.Base(p)))
		np, err := moveFile(p, dstDir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		s.idx.remove(panelID, p)
		s.idx.add(panelID, np)
		moves = append(moves, core.FileMove{From: p, To: np})
	}
	err := errors.Join(errs...)
	if err != nil {
		s.log.Error("route files failed",
			"op", "route_files", "worker", "watcher", "panel_number", panelID,
			"status_to", string(to), "moves", len(moves), "err", err)
	} else if len(moves) > 0 {
		s.log.Info("files routed",
			"op", "route_files", "worker", "watcher", "panel_number", panelID,
			"status_to", string(to), "moves", len(moves))
	}
	return moves, err
}

// Run blocks until ctx is cancelled. All mutable loop state (timers, retries) is owned by
// this goroutine, so no locking is needed besides the index.
func (s *Service) Run(ctx context.Context, reg Registrar) error {
	defer s.fsw.Close()
	defer s.log.Info("file watcher stopped", "worker", "watcher", "op", "watch_stop")
	pending := make(map[string]*time.Timer)
	retries := make(map[string]int)
	defer func() {
		for _, t := range pending {
			t.Stop()
		}
	}()

	s.maybeImport(ctx, reg)
	var rescan <-chan time.Time
	if s.opts.RescanEvery > 0 {
		t := time.NewTicker(s.opts.RescanEvery)
		defer t.Stop()
		rescan = t.C
	}
	for _, p := range s.scanDir(s.opts.InboxDir) { // prints that arrived while the app was closed
		s.handleSettled(ctx, reg, p)
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-rescan:
			s.rescan()
		case ev, ok := <-s.fsw.Events:
			if !ok {
				return nil
			}
			s.onFsEvent(ctx, ev, pending)
		case err, ok := <-s.fsw.Errors:
			if !ok {
				return nil
			}
			s.log.Error("fsnotify failed", "op", "watch", "worker", "watcher", "err", err)
		case path := <-s.settled:
			delete(pending, path)
			if s.handleSettled(ctx, reg, path) && retries[path] < maxRetries {
				retries[path]++
				s.schedule(ctx, path, pending)
			} else {
				delete(retries, path)
			}
		}
	}
}

func (s *Service) onFsEvent(ctx context.Context, ev fsnotify.Event, pending map[string]*time.Timer) {
	if s.led.hit(ev.Name) {
		return // an echo of our own move or copy: the index is already up to date
	}
	panelID, ok := s.parsePanelID(ev.Name)
	if !ok {
		return
	}
	inInbox := samePath(filepath.Dir(ev.Name), s.opts.InboxDir)
	switch {
	case ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename):
		s.idx.remove(panelID, ev.Name)
		if t, ok := pending[ev.Name]; ok {
			t.Stop()
			delete(pending, ev.Name)
		}
	case ev.Has(fsnotify.Create) || ev.Has(fsnotify.Write):
		if inInbox {
			s.schedule(ctx, ev.Name, pending) // fresh prints are inspected once writes go quiet
		} else if info, err := os.Lstat(ev.Name); err == nil && info.Mode().IsRegular() {
			s.idx.add(panelID, ev.Name) // a regular file appeared in a status folder
		}
	}
}

// schedule (re)arms a per-file debounce timer; the file is processed once writes go quiet.
func (s *Service) schedule(ctx context.Context, path string, pending map[string]*time.Timer) {
	if t, ok := pending[path]; ok {
		t.Reset(s.opts.Debounce)
		return
	}
	pending[path] = time.AfterFunc(s.opts.Debounce, func() {
		select {
		case s.settled <- path:
		case <-ctx.Done():
		}
	})
}

// handleSettled processes one stable inbox file. Returns true when the caller should retry later.
func (s *Service) handleSettled(ctx context.Context, reg Registrar, path string) (retry bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false // already moved, removed, or a symlink/special file
	}
	if info.Size() == 0 {
		return true
	}
	panelID, ok := s.parsePanelID(path)
	if !ok {
		return false
	}

	if strings.HasPrefix(filepath.Base(path), attachPrefix) {
		return false // hand-attached files are never treated as fresh prints
	}

	if existing := s.idx.others(panelID, path); len(existing) > 0 {
		s.reportDuplicate(ctx, reg, panelID, path, existing, "")
		return false
	}
	panel, created, err := reg.EnsurePanel(ctx, panelID, core.StatusReadyToBackCheck, actorWatcher)
	if err != nil {
		s.log.Error("register panel failed",
			"op", "inbox_register", "worker", "watcher", "panel_number", panelID,
			"status_to", string(core.StatusReadyToBackCheck), "err", err)
		s.emit(ctx, Event{Type: EventError, PanelID: panelID, Path: path, Message: "Cannot register " + panelID + ": " + err.Error()})
		return false
	}
	// A hand-made task that still waits for its first drawing accepts the file instead of calling it a duplicate.
	awaiting := !created && panel.Manual && s.idx.count(panelID) == 0
	if !created && !awaiting { // panel is tracked already, even though its file is gone → still a re-print
		if _, err := os.Stat(path); err != nil {
			return false // another client has just filed this very print
		}
		s.reportDuplicate(ctx, reg, panelID, path, nil, fmt.Sprintf(" (current status: %s)", panel.Status))
		return false
	}
	s.led.mark(path, filepath.Join(s.opts.StatusDirs[panel.Status], filepath.Base(path)))
	newPath, err := moveFile(path, s.opts.StatusDirs[panel.Status])
	if err != nil {
		s.log.Error("route new print failed",
			"op", "inbox_register", "worker", "watcher", "panel_number", panelID,
			"status_to", string(panel.Status), "err", err)
		s.emit(ctx, Event{Type: EventError, PanelID: panelID, Path: path, Message: "Cannot file " + panelID + ": " + err.Error()})
		return false
	}
	s.idx.add(panelID, newPath)
	if err := reg.RecordEvent(ctx, core.ActionFileMoved, panelID, actorWatcher, path+" -> "+newPath); err != nil {
		s.log.Error("record move failed",
			"op", "inbox_register", "worker", "watcher", "panel_number", panelID, "err", err)
	}
	msg := fmt.Sprintf("New drawing %s registered as Ready to Back Check", panelID)
	if awaiting {
		msg = fmt.Sprintf("Drawing received for %s (status: %s)", panelID, panel.Status)
	}
	s.log.Info("drawing registered",
		"op", "inbox_register", "worker", "watcher", "panel_number", panelID,
		"status_to", string(panel.Status), "awaiting", awaiting)
	s.emit(ctx, Event{Type: EventRegistered, PanelID: panelID, Path: newPath, Message: msg})
	return false
}

func (s *Service) reportDuplicate(ctx context.Context, reg Registrar, panelID, path string, existing []string, note string) {
	identical := len(existing) > 0 && sameContent(path, existing[0])
	kind := "Duplicate print"
	if identical {
		kind = "Duplicate print (identical content)"
	}
	msg := fmt.Sprintf("%s: %s already exists%s. New file stays in Inbox: %s", kind, panelID, note, filepath.Base(path))
	if err := reg.RecordEvent(ctx, core.ActionDuplicatePrint, panelID, actorWatcher, path); err != nil {
		s.log.Error("record duplicate failed",
			"op", "duplicate_detection", "worker", "watcher", "panel_number", panelID, "err", err)
	}
	s.log.Warn("duplicate print detected",
		"op", "duplicate_detection", "worker", "watcher", "panel_number", panelID,
		"identical", identical, "existing", len(existing))
	s.emit(ctx, Event{Type: EventDuplicate, PanelID: panelID, Path: path, Existing: existing, Identical: identical, Message: msg})
}

// importExisting registers files that already sit in status folders, so the folder tree
// becomes the initial source of truth when the app starts on an existing project.
func (s *Service) importExisting(ctx context.Context, reg Registrar) {
	imported := 0
	for _, st := range core.AllStatuses {
		dir, ok := s.opts.StatusDirs[st]
		if !ok {
			continue
		}
		seen := make(map[string]struct{})
		for _, p := range s.scanDir(dir) {
			id, _ := s.parsePanelID(p)
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			if _, _, err := reg.EnsurePanel(ctx, id, st, actorImport); err != nil {
				s.log.Error("import panel failed",
					"op", "import", "worker", "watcher", "panel_number", id, "status_to", string(st), "err", err)
			} else {
				imported++
			}
		}
	}
	if imported > 0 {
		s.log.Info("drawings imported from status folders", "op", "import", "worker", "watcher", "panels", imported)
	}
}

func (s *Service) emit(ctx context.Context, ev Event) {
	select {
	case s.events <- ev:
	case <-ctx.Done():
	}
}

func (s *Service) isInbox(dir string) bool { return samePath(dir, s.opts.InboxDir) }

func (s *Service) watchedDirs() []string {
	dirs := []string{s.opts.InboxDir}
	for _, st := range core.AllStatuses {
		if d, ok := s.opts.StatusDirs[st]; ok {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

func (s *Service) scanDir(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		s.log.Warn("scan dir failed", "op", "scan", "worker", "watcher", "dir", dir, "err", err)
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		// Never index symlinks or special files: a link placed in a shared folder could
		// otherwise expose an arbitrary local file through the read-only /drawing route.
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if _, ok := s.parsePanelID(p); ok {
			out = append(out, p)
		}
	}
	return out
}

func (s *Service) parsePanelID(path string) (string, bool) {
	base := filepath.Base(path)
	if strings.HasPrefix(base, attachPrefix) { // starts with "@", then the panel number, then "@" and the original name: a file attached by hand, any type
		rest := base[len(attachPrefix):]
		i := strings.Index(rest, attachPrefix)
		if i <= 0 {
			return "", false
		}
		id, err := core.NormalizePanelID(rest[:i])
		if err != nil {
			return "", false
		}
		return id, true
	}
	if _, ok := s.opts.Extensions[strings.ToLower(filepath.Ext(path))]; !ok {
		return "", false
	}
	m := s.opts.PanelPattern.FindStringSubmatch(filepath.Base(path))
	if len(m) < 2 || m[1] == "" {
		return "", false
	}
	return strings.ToUpper(m[1]), true
}

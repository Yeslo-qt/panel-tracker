// Package intake watches "drop folders" (a shared network folder, a Nextcloud / Yandex Disk sync
// folder …) and reports files that arrived there. It decides NOTHING about panels: it waits until a
// file has stopped changing and hands it to core.Service.IntakeFile, which records it in PostgreSQL
// and queues the real work.
//
// Network shares and cloud clients often miss or reorder file-system events, so the folders are
// scanned on a timer; fsnotify only makes the next scan come sooner.
package intake

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// Source is one drop folder.
type Source struct {
	Name   string      // short unique name, part of the fingerprint
	Path   string      // folder to watch (not recursive)
	Target core.Status // status a file dropped here stands for
	Mode   string      // "move" (default) or "copy"
	Create bool        // register panels that do not exist yet
}

// Options tune the scan.
type Options struct {
	Node       string              // this machine; the adoption job is pinned to it
	Poll       time.Duration       // scan interval (default 5s)
	Settle     time.Duration       // a file must stay unchanged this long before it counts as arrived (default 5s)
	Pattern    *regexp.Regexp      // panel number in the file name (one capture group)
	Extensions map[string]struct{} // accepted extensions; empty = any
}

// Submitter is implemented by core.Service.
type Submitter interface {
	IntakeFile(ctx context.Context, r core.IntakeRequest) (core.IntakeOutcome, error)
}

type track struct {
	size  int64
	mod   time.Time
	since time.Time
	done  bool
}

type Watcher struct {
	sources []Source
	opts    Options
	sub     Submitter
	log     *slog.Logger
	now     func() time.Time
	seen    map[string]*track // only touched by the Run goroutine
	lastErr map[string]string
}

func New(sources []Source, opts Options, sub Submitter, log *slog.Logger) *Watcher {
	if opts.Poll <= 0 {
		opts.Poll = 5 * time.Second
	}
	if opts.Settle <= 0 {
		opts.Settle = 5 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	for i := range sources {
		if sources[i].Mode == "" {
			sources[i].Mode = "move"
		}
	}
	return &Watcher{sources: sources, opts: opts, sub: sub, log: log, now: time.Now,
		seen: make(map[string]*track), lastErr: make(map[string]string)}
}

func (w *Watcher) Name() string { return "drop-folder intake" }

// Run blocks until ctx is cancelled.
func (w *Watcher) Run(ctx context.Context) error {
	w.log.Info("drop-folder worker started",
		"worker", "intake", "op", "intake_start", "sources", len(w.sources), "poll", w.opts.Poll, "settle", w.opts.Settle)
	defer w.log.Info("drop-folder worker stopped", "worker", "intake", "op", "intake_stop")
	wake := make(chan struct{}, 1)
	if fsw, err := fsnotify.NewWatcher(); err != nil {
		w.log.Warn("file events are unavailable for the drop folders, polling only",
			"op", "intake", "worker", "intake", "err", err)
	} else {
		defer fsw.Close()
		for _, s := range w.sources {
			if err := fsw.Add(s.Path); err != nil {
				w.log.Warn("cannot watch a drop folder for events, polling only",
					"op", "intake", "worker", "intake", "source", s.Name, "err", err)
			}
		}
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case _, ok := <-fsw.Events:
					if !ok {
						return
					}
					select {
					case wake <- struct{}{}:
					default:
					}
				case _, ok := <-fsw.Errors:
					if !ok {
						return
					}
				}
			}
		}()
	}

	tick := time.NewTicker(w.opts.Poll)
	defer tick.Stop()
	w.scanAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			w.scanAll(ctx)
		case <-wake:
			select { // a burst of events becomes one scan
			case <-time.After(time.Second):
			case <-ctx.Done():
				return nil
			}
			w.scanAll(ctx)
		}
	}
}

func (w *Watcher) scanAll(ctx context.Context) {
	present := make(map[string]bool)
	for _, src := range w.sources {
		if ctx.Err() != nil {
			return
		}
		w.scan(ctx, src, present)
	}
	for p := range w.seen { // forget files that left the folder
		if !present[p] {
			delete(w.seen, p)
		}
	}
}

func (w *Watcher) scan(ctx context.Context, src Source, present map[string]bool) {
	entries, err := os.ReadDir(src.Path)
	if err != nil {
		if msg := err.Error(); w.lastErr[src.Name] != msg { // log a persistent problem once, not every scan
			w.lastErr[src.Name] = msg
			w.log.Warn("cannot read the drop folder",
				"op", "intake", "worker", "intake", "source", src.Name, "err", err)
		}
		return
	}
	delete(w.lastErr, src.Name)
	now := w.now()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !e.Type().IsRegular() || Ignored(name) {
			continue
		}
		if len(w.opts.Extensions) > 0 {
			if _, ok := w.opts.Extensions[strings.ToLower(filepath.Ext(name))]; !ok {
				continue
			}
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		full := filepath.Join(src.Path, name)
		present[full] = true
		tr := w.seen[full]
		if tr == nil || tr.size != info.Size() || !tr.mod.Equal(info.ModTime()) {
			w.seen[full] = &track{size: info.Size(), mod: info.ModTime(), since: now} // new or still changing
			continue
		}
		if tr.done || info.Size() == 0 || now.Sub(tr.since) < w.opts.Settle {
			continue
		}
		w.submit(ctx, src, full, name, info, tr)
	}
}

func (w *Watcher) submit(ctx context.Context, src Source, full, name string, info os.FileInfo, tr *track) {
	panelID := w.panelID(name)
	out, err := w.sub.IntakeFile(ctx, core.IntakeRequest{
		Source: src.Name, Path: full, Name: name,
		Fingerprint: Fingerprint(src.Name, name, info.Size(), info.ModTime()),
		PanelID:     panelID,
		Target:      src.Target, Mode: src.Mode, Create: src.Create, Node: w.opts.Node,
	})
	if err != nil {
		w.log.Error("intake failed, will try again",
			"op", "intake", "worker", "intake", "panel_number", panelID, "source", src.Name, "file", name, "err", err)
		return // not marked done: the next scan retries
	}
	tr.done = true
	w.log.Info("drop folder processed",
		"op", "intake", "worker", "intake", "panel_number", panelID, "source", src.Name,
		"file", name, "outcome", out.Outcome, "status_to", string(src.Target), "note", out.Message)
}

func (w *Watcher) panelID(name string) string {
	if w.opts.Pattern == nil {
		return ""
	}
	m := w.opts.Pattern.FindStringSubmatch(name)
	if len(m) < 2 || m[1] == "" {
		return ""
	}
	id, err := core.NormalizePanelID(m[1])
	if err != nil {
		return ""
	}
	return id
}

// Fingerprint identifies ONE arrival. A file that is replaced by a new version has another size or
// time and therefore counts as a new arrival; the same file seen twice does not.
func Fingerprint(source, name string, size int64, mod time.Time) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|%d", source, name, size, mod.UnixNano())))
	return hex.EncodeToString(sum[:16])
}

var tempSuffixes = []string{".tmp", ".temp", ".part", ".partial", ".crdownload", ".download", ".filepart", ".swp", ".bak", ".lnk"}

// Ignored reports names that are never real arrivals: hidden and lock files, partial downloads,
// editor and sync-client temporaries, and conflict copies.
func Ignored(name string) bool {
	lower := strings.ToLower(name)
	switch {
	case strings.HasPrefix(name, "."), strings.HasPrefix(name, "~"):
		return true // hidden files, Office lock files (~$x.docx), Nextcloud ".name.~tmp"
	case lower == "desktop.ini", lower == "thumbs.db":
		return true
	case strings.Contains(lower, "conflicted copy"), strings.Contains(lower, ".sync-conflict"):
		return true
	}
	for _, s := range tempSuffixes {
		if strings.HasSuffix(lower, s) {
			return true
		}
	}
	return false
}

package watcher

import (
	"context"
	"os"
	"path/filepath"

	"panel-tracker/internal/core"
)

// InPlace implements core.FileRouter: do all files of the panel sit in the folder of the status?
func (s *Service) InPlace(panelID string, to core.Status) bool {
	dir, ok := s.opts.StatusDirs[to]
	if !ok {
		return true
	}
	for _, p := range s.idx.paths(panelID) {
		if _, err := os.Stat(p); err != nil {
			continue // already gone
		}
		if !samePath(filepath.Dir(p), dir) {
			return false
		}
	}
	return true
}

// maybeImport bootstraps an EMPTY database from the folder tree. A populated database is never
// touched: from then on PostgreSQL decides where files belong, not the folder they happen to be in.
func (s *Service) maybeImport(ctx context.Context, reg Registrar) {
	switch s.opts.ImportMode {
	case "never":
		return
	case "always":
		s.importExisting(ctx, reg)
	default: // "auto"
		has, err := reg.HasPanels(ctx)
		if err != nil {
			s.log.Error("check for existing panels failed", "op", "import", "worker", "watcher", "err", err)
			return
		}
		if !has {
			s.log.Info("database is empty: importing drawings from the status folders", "op", "import", "worker", "watcher")
			s.importExisting(ctx, reg)
		}
	}
}

// rescan rebuilds the file index from disk. fsnotify can miss events on network shares, so this
// runs periodically; moves ordered by the database keep the index exact in between.
func (s *Service) rescan() {
	fresh := make(map[string]map[string]struct{})
	for _, st := range core.AllStatuses {
		dir, ok := s.opts.StatusDirs[st]
		if !ok {
			continue
		}
		for _, p := range s.scanDir(dir) {
			id, ok := s.parsePanelID(p)
			if !ok {
				continue
			}
			set := fresh[id]
			if set == nil {
				set = make(map[string]struct{})
				fresh[id] = set
			}
			set[filepath.Clean(p)] = struct{}{}
		}
	}
	s.idx.replace(fresh)
	s.log.Debug("file index rebuilt", "op", "rescan", "worker", "watcher", "panels", len(fresh))
}

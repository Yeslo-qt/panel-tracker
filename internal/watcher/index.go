package watcher

import (
	"path/filepath"
	"sort"
	"sync"
)

// index maps panelID -> set of absolute file paths of the *accepted* drawings
// (files that live in status folders). Inbox files are deliberately not indexed.
// Safe for concurrent use: the watcher loop writes, Wails-bound calls read.
type index struct {
	mu    sync.RWMutex
	files map[string]map[string]struct{}
}

func newIndex() *index {
	return &index{files: make(map[string]map[string]struct{})}
}

func (i *index) add(panelID, path string) {
	path = filepath.Clean(path)
	i.mu.Lock()
	defer i.mu.Unlock()
	set := i.files[panelID]
	if set == nil {
		set = make(map[string]struct{})
		i.files[panelID] = set
	}
	set[path] = struct{}{}
}

func (i *index) remove(panelID, path string) {
	path = filepath.Clean(path)
	i.mu.Lock()
	defer i.mu.Unlock()
	if set := i.files[panelID]; set != nil {
		delete(set, path)
		if len(set) == 0 {
			delete(i.files, panelID)
		}
	}
}

func (i *index) paths(panelID string) []string {
	i.mu.RLock()
	defer i.mu.RUnlock()
	set := i.files[panelID]
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Slice(out, func(a, b int) bool {
		if aa, ab := isAttachment(out[a]), isAttachment(out[b]); aa != ab {
			return !aa // drawings first, hand-attached files after them
		}
		return out[a] < out[b]
	})
	return out
}

// replace swaps the whole index (used by the periodic rescan).
func (i *index) replace(files map[string]map[string]struct{}) {
	i.mu.Lock()
	i.files = files
	i.mu.Unlock()
}

func (i *index) others(panelID, except string) []string {
	var out []string
	for _, p := range i.paths(panelID) {
		if !samePath(p, except) {
			out = append(out, p)
		}
	}
	return out
}

func (i *index) count(panelID string) int {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return len(i.files[panelID])
}

package watcher

import (
	"path/filepath"
	"sync"
	"time"
)

const ledgerTTL = 3 * time.Second

// ledger remembers the paths the app is about to touch itself (moves ordered by the database,
// ingestion of a print, copies of attachments). fsnotify reports those as ordinary events a moment
// later; ignoring them keeps the app from reacting to its own work. The index is already updated by
// the code that did the move, so nothing is lost. Loops are impossible by construction anyway:
// only Inbox events start work, and status-folder events merely refresh the index.
type ledger struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func newLedger() *ledger { return &ledger{until: make(map[string]time.Time)} }

func (l *ledger) mark(paths ...string) {
	now := time.Now()
	exp := now.Add(ledgerTTL)
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.until) > 1024 { // sweep expired entries so the map cannot grow forever
		for p, t := range l.until {
			if now.After(t) {
				delete(l.until, p)
			}
		}
	}
	for _, p := range paths {
		l.until[filepath.Clean(p)] = exp
	}
}

func (l *ledger) hit(path string) bool {
	path = filepath.Clean(path)
	l.mu.Lock()
	defer l.mu.Unlock()
	exp, ok := l.until[path]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(l.until, path)
		return false
	}
	return true
}

// keyedMutex serialises file operations per panel (a status move and an attachment copy must not
// interleave). Entries stay for the life of the process: thousands of panels cost a few KB.
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (k *keyedMutex) lock(key string) (unlock func()) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*sync.Mutex)
	}
	m, ok := k.locks[key]
	if !ok {
		m = &sync.Mutex{}
		k.locks[key] = m
	}
	k.mu.Unlock()
	m.Lock()
	return m.Unlock
}

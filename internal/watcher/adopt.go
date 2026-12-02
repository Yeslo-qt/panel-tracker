package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"panel-tracker/internal/core"
)

// AdoptFile implements core.FileRouter for the drop-folder intake: it takes a file that arrived in
// an external folder into the folder of the panel's status.
//
//   - Idempotent: if an identical copy is already there (an earlier attempt copied it but could not
//     remove the source) that copy is returned instead of making another one.
//   - Drawing names the pattern recognises for this panel keep their name; anything else becomes a
//     hand-attached file "@PANEL@name", exactly like a file the user picked.
//   - Never overwrites: a name clash gets a " (2)" suffix.
//   - mode "move" removes the source only AFTER the copy succeeded.
func (s *Service) AdoptFile(ctx context.Context, panelID, src string, to core.Status, mode string) (string, error) {
	defer s.locks.lock(panelID)()
	dstDir, ok := s.opts.StatusDirs[to]
	if !ok {
		return "", fmt.Errorf("no folder configured for status %q", to)
	}
	info, err := os.Lstat(src)
	if err != nil {
		return "", fmt.Errorf("source file %s: %w", filepath.Base(src), err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("only regular files can be taken over")
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", fmt.Errorf("create %s: %w", dstDir, err)
	}

	for _, p := range s.idx.paths(panelID) {
		if sameContent(src, p) {
			s.finishAdopt(src, mode)
			return p, nil
		}
	}

	name := filepath.Base(src)
	if id, recognised := s.parsePanelID(src); !recognised || id != panelID {
		name = attachPrefix + panelID + attachPrefix + sanitizeName(name)
	}
	for n := 1; n <= 99; n++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		candidate := name
		if n > 1 {
			candidate = withSuffix(name, n)
		}
		dst := filepath.Join(dstDir, candidate)
		s.led.mark(dst)
		if err := copyFile(src, dst); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return "", fmt.Errorf("copy %s: %w", filepath.Base(src), err)
		}
		s.idx.add(panelID, dst)
		s.finishAdopt(src, mode)
		return dst, nil
	}
	return "", errors.New("too many files with the same name")
}

func (s *Service) finishAdopt(src, mode string) {
	if mode != "move" {
		return
	}
	if err := os.Remove(src); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.log.Warn("copied, but could not remove the source", "file", filepath.Base(src), "err", err)
	}
}

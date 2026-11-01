package watcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"panel-tracker/internal/core"
)

// attachPrefix marks files the user attached by hand. Their names are "@<PANEL>@<original name>",
// so the link to the panel lives in the file name: it survives restarts, status moves and any
// custom panel number, and it can never collide with the drawing-name pattern.
const attachPrefix = "@"

func isAttachment(path string) bool { return strings.HasPrefix(filepath.Base(path), attachPrefix) }

// ImportFile implements core.FileRouter: copy src into the status folder, named for the panel.
func (s *Service) ImportFile(ctx context.Context, panelID, src string, to core.Status) (string, error) {
	defer s.locks.lock(panelID)()
	dstDir, ok := s.opts.StatusDirs[to]
	if !ok {
		return "", fmt.Errorf("no folder configured for status %q", to)
	}
	if panelID == "" || strings.ContainsAny(panelID, "@/\\:*?\"<>|") {
		return "", fmt.Errorf("panel number %q cannot be used in file names", panelID)
	}
	info, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", filepath.Base(src), err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("only regular files can be attached")
	}
	if limit := s.opts.MaxAttachBytes; limit > 0 && info.Size() > limit {
		return "", fmt.Errorf("%s is %d MB, the attachment limit is %d MB", filepath.Base(src), info.Size()>>20, limit>>20)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", fmt.Errorf("create %s: %w", dstDir, err)
	}

	base := attachPrefix + panelID + attachPrefix + sanitizeName(filepath.Base(src))
	for n := 1; n <= 99; n++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		name := base
		if n > 1 {
			name = withSuffix(base, n)
		}
		dst := filepath.Join(dstDir, name)
		s.led.mark(dst)
		if err := copyFile(src, dst); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue // same name already attached: try "name (2).ext"
			}
			return "", fmt.Errorf("copy %s: %w", filepath.Base(src), err)
		}
		s.idx.add(panelID, dst)
		return dst, nil
	}
	return "", errors.New("too many attachments with the same name")
}

// sanitizeName keeps a Windows-safe, reasonably short file name.
func sanitizeName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteRune('_')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimRight(b.String(), ". ")
	if out == "" {
		out = "file"
	}
	const maxRunes = 100
	if r := []rune(out); len(r) > maxRunes {
		ext := filepath.Ext(out)
		if len([]rune(ext)) > 15 {
			ext = ""
		}
		out = string(r[:maxRunes-len([]rune(ext))]) + ext
	}
	return out
}

func withSuffix(name string, n int) string {
	ext := filepath.Ext(name)
	return fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
}

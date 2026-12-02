package watcher

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"panel-tracker/internal/core"
)

// A symlink dropped into a shared status folder must never enter the index: /drawing and
// OpenPanelFile read the index and would otherwise serve an arbitrary local file.
func TestScanDirAndFilesSkipSymlinks(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	regular := write("N001.png", "drawing")
	target := write("secret.txt", "secret")
	link := filepath.Join(dir, "N002.png")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}

	s := &Service{
		opts: Options{
			InboxDir:     dir,
			StatusDirs:   map[core.Status]string{core.StatusReadyToBackCheck: dir},
			Extensions:   map[string]struct{}{".png": {}},
			PanelPattern: regexp.MustCompile(`(?i)^([A-Z]{1,3}\d{2,5})`),
		},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		idx: newIndex(),
	}

	got := s.scanDir(dir)
	if len(got) != 1 || !samePath(got[0], regular) {
		t.Fatalf("scanDir = %v, want only %s", got, regular)
	}

	s.idx.add("N001", regular)
	s.idx.add("N002", link)
	if files := s.Files("N001"); len(files) != 1 {
		t.Fatalf("Files(N001) = %v, want the regular drawing", files)
	}
	if files := s.Files("N002"); len(files) != 0 {
		t.Fatalf("Files(N002) = %v, want the symlink to be ignored", files)
	}
}

package compare

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Entry statuses.
const (
	StatusAdded    = "added"
	StatusRemoved  = "removed"
	StatusModified = "modified"
	StatusSame     = "same"
)

// maxHashBytes: bigger files with equal size are compared by modification time instead of content.
const maxHashBytes = 128 << 20

type DiffEntry struct {
	Path   string `json:"path"` // slash-separated, relative to the folder
	Status string `json:"status"`
	Kind   string `json:"kind"` // text | image | other
	SizeA  int64  `json:"sizeA"`
	SizeB  int64  `json:"sizeB"`
}

type FolderDiff struct {
	Entries  []DiffEntry `json:"entries"`
	Added    int         `json:"added"`
	Removed  int         `json:"removed"`
	Modified int         `json:"modified"`
	Same     int         `json:"same"`
	FilesA   int         `json:"filesA"`
	FilesB   int         `json:"filesB"`
}

type fileInfo struct {
	size int64
	mod  int64
	abs  string
}

// walk lists regular files below root, skipping ignored names and never following symlinks.
func (r *Registry) walk(ctx context.Context, root string) (map[string]fileInfo, error) {
	out := make(map[string]fileInfo)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			return nil // unreadable entry: skip it
		}
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if p == root {
			return nil
		}
		if _, skip := r.lim.Ignore[strings.ToLower(d.Name())]; skip {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if len(out) >= r.lim.MaxFiles {
			return fmt.Errorf("%w (limit %d): pick a smaller folder", ErrTooManyFiles, r.lim.MaxFiles)
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		out[filepath.ToSlash(rel)] = fileInfo{size: info.Size(), mod: info.ModTime().UnixNano(), abs: p}
		return nil
	})
	return out, err
}

// Diff compares two picked folders (read-only).
func (r *Registry) Diff(ctx context.Context, aID, bID string) (FolderDiff, error) {
	a, err := r.folder(aID)
	if err != nil {
		return FolderDiff{}, err
	}
	b, err := r.folder(bID)
	if err != nil {
		return FolderDiff{}, err
	}
	fa, err := r.walk(ctx, a.Path)
	if err != nil {
		return FolderDiff{}, fmt.Errorf("scan %s: %w", a.Name, err)
	}
	fb, err := r.walk(ctx, b.Path)
	if err != nil {
		return FolderDiff{}, fmt.Errorf("scan %s: %w", b.Name, err)
	}

	names := make([]string, 0, len(fa)+len(fb))
	for n := range fa {
		names = append(names, n)
	}
	for n := range fb {
		if _, ok := fa[n]; !ok {
			names = append(names, n)
		}
	}
	sort.Strings(names)

	out := FolderDiff{Entries: make([]DiffEntry, 0, len(names)), FilesA: len(fa), FilesB: len(fb)}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return FolderDiff{}, err
		}
		ea, inA := fa[name]
		eb, inB := fb[name]
		e := DiffEntry{Path: name, Kind: ClassifyName(name), SizeA: ea.size, SizeB: eb.size}
		switch {
		case inA && !inB:
			e.Status = StatusRemoved
			out.Removed++
		case !inA && inB:
			e.Status = StatusAdded
			out.Added++
		case sameFile(ea, eb):
			e.Status = StatusSame
			out.Same++
		default:
			e.Status = StatusModified
			out.Modified++
		}
		out.Entries = append(out.Entries, e)
	}
	return out, nil
}

func sameFile(a, b fileInfo) bool {
	if a.size != b.size {
		return false
	}
	if a.size == 0 {
		return true
	}
	if a.size > maxHashBytes {
		return a.mod == b.mod
	}
	ha, errA := hashFile(a.abs)
	hb, errB := hashFile(b.abs)
	return errA == nil && errB == nil && ha == hb
}

func hashFile(path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

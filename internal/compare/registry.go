package compare

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

var (
	ErrUnknownHandle = errors.New("unknown or expired selection: pick the file or folder again")
	ErrTooLarge      = errors.New("too large to compare")
	ErrBinary        = errors.New("binary file, no text comparison available")
	ErrTooManyFiles  = errors.New("folder has too many files")
	ErrNotAllowed    = errors.New("path is outside the selected folder")
	ErrUnsupported   = errors.New("only regular files and folders can be compared")
	ErrWrongKind     = errors.New("wrong selection type")
)

// Handle is a file or folder the user picked in a native dialog. All reads go through the ID and
// the registry, so JavaScript can never ask for a path the user did not pick; Path is informational
// (the folder label in the UI) and is never accepted back from the frontend.
type Handle struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"` // "file" | "folder"
	Name    string `json:"name"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Content string `json:"content"` // files only: text | image | other
}

// TextContent is a decoded text file.
type TextContent struct {
	Name  string `json:"name"`
	Text  string `json:"text"`
	Bytes int64  `json:"bytes"`
	Lines int    `json:"lines"`
	Lossy bool   `json:"lossy"` // invalid UTF-8 was replaced
}

// Registry is the allow-list of picked paths. Safe for concurrent use.
type Registry struct {
	lim   Limits
	mu    sync.Mutex
	items map[string]Handle
	order []string
}

func NewRegistry(lim Limits) *Registry {
	if lim.MaxHandles <= 0 {
		lim.MaxHandles = 32
	}
	if lim.Ignore == nil {
		lim.Ignore = map[string]struct{}{}
	}
	return &Registry{lim: lim, items: make(map[string]Handle)}
}

func (r *Registry) View() LimitsView {
	return LimitsView{MaxTextBytes: r.lim.MaxTextBytes, MaxImageBytes: r.lim.MaxImageBytes, MaxFiles: r.lim.MaxFiles}
}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Register remembers a path chosen by the user and returns its handle.
func (r *Registry) Register(path string) (Handle, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Handle{}, err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return Handle{}, fmt.Errorf("open %s: %w", abs, err)
	}
	info, err := os.Stat(real)
	if err != nil {
		return Handle{}, fmt.Errorf("open %s: %w", real, err)
	}
	h := Handle{Path: real, Name: filepath.Base(real)}
	switch {
	case info.IsDir():
		h.Kind = "folder"
	case info.Mode().IsRegular():
		h.Kind = "file"
		h.Size = info.Size()
		h.Content = ClassifyName(h.Name)
	default:
		return Handle{}, ErrUnsupported
	}
	if h.ID, err = newID(); err != nil {
		return Handle{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[h.ID] = h
	r.order = append(r.order, h.ID)
	for len(r.order) > r.lim.MaxHandles {
		delete(r.items, r.order[0])
		r.order = r.order[1:]
	}
	return h, nil
}

// Release forgets a handle.
func (r *Registry) Release(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.items, id)
	for i, v := range r.order {
		if v == id {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
}

func (r *Registry) get(id string) (Handle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.items[id]
	if !ok {
		return Handle{}, ErrUnknownHandle
	}
	return h, nil
}

func (r *Registry) folder(id string) (Handle, error) {
	h, err := r.get(id)
	if err != nil {
		return Handle{}, err
	}
	if h.Kind != "folder" {
		return Handle{}, fmt.Errorf("%w: %s is not a folder", ErrWrongKind, h.Name)
	}
	return h, nil
}

func inside(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolve maps (handle, relative path) to a real file path and guarantees it stays inside the
// picked root, even through symlinks and ".." tricks.
func resolve(h Handle, rel string) (string, error) {
	if h.Kind == "file" {
		if rel != "" {
			return "", ErrNotAllowed
		}
		return h.Path, nil
	}
	rel = filepath.FromSlash(rel)
	if rel == "" || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" {
		return "", ErrNotAllowed
	}
	if runtime.GOOS == "windows" && strings.Contains(rel, ":") { // NTFS alternate data streams
		return "", ErrNotAllowed
	}
	full := filepath.Join(h.Path, rel)
	if !inside(h.Path, full) {
		return "", ErrNotAllowed
	}
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", err
	}
	if !inside(h.Path, real) {
		return "", ErrNotAllowed
	}
	return real, nil
}

// ReadText reads a picked file (rel == "") or a file inside a picked folder as text.
func (r *Registry) ReadText(id, rel string) (TextContent, error) {
	h, err := r.get(id)
	if err != nil {
		return TextContent{}, err
	}
	p, err := resolve(h, rel)
	if err != nil {
		return TextContent{}, err
	}
	name := filepath.Base(p)
	info, err := os.Stat(p)
	if err != nil {
		return TextContent{}, fmt.Errorf("read %s: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return TextContent{}, ErrUnsupported
	}
	if info.Size() > r.lim.MaxTextBytes {
		return TextContent{}, fmt.Errorf("%w: %s is %s, the limit is %s", ErrTooLarge, name, human(info.Size()), human(r.lim.MaxTextBytes))
	}
	f, err := os.Open(p)
	if err != nil {
		return TextContent{}, fmt.Errorf("open %s: %w", name, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, r.lim.MaxTextBytes+1))
	if err != nil {
		return TextContent{}, fmt.Errorf("read %s: %w", name, err)
	}
	if int64(len(data)) > r.lim.MaxTextBytes {
		return TextContent{}, fmt.Errorf("%w: %s, the limit is %s", ErrTooLarge, name, human(r.lim.MaxTextBytes))
	}
	text, lossy, err := decodeText(data)
	if err != nil {
		return TextContent{}, fmt.Errorf("%w: %s", err, name)
	}
	lines := 0
	if text != "" {
		lines = strings.Count(text, "\n") + 1
	}
	return TextContent{Name: name, Text: text, Bytes: int64(len(data)), Lines: lines, Lossy: lossy}, nil
}

func decodeText(data []byte) (text string, lossy bool, err error) {
	switch {
	case len(data) >= 2 && data[0] == 0xFF && data[1] == 0xFE:
		return decodeUTF16(data[2:], false), false, nil
	case len(data) >= 2 && data[0] == 0xFE && data[1] == 0xFF:
		return decodeUTF16(data[2:], true), false, nil
	}
	probe := data
	if len(probe) > 8000 {
		probe = probe[:8000]
	}
	if bytes.IndexByte(probe, 0) >= 0 {
		return "", false, ErrBinary
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(data) {
		return string(data), false, nil
	}
	return strings.ToValidUTF8(string(data), "\uFFFD"), true, nil
}

func decodeUTF16(b []byte, bigEndian bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(u))
}

// ImagePath returns the real path of an image the UI may display.
func (r *Registry) ImagePath(id, rel string) (string, error) {
	h, err := r.get(id)
	if err != nil {
		return "", err
	}
	p, err := resolve(h, rel)
	if err != nil {
		return "", err
	}
	if _, ok := imageTypes[strings.ToLower(filepath.Ext(p))]; !ok {
		return "", ErrUnsupported
	}
	info, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrUnsupported
	}
	if info.Size() > r.lim.MaxImageBytes {
		return "", fmt.Errorf("%w: image is %s, the limit is %s", ErrTooLarge, human(info.Size()), human(r.lim.MaxImageBytes))
	}
	return p, nil
}

// ServeImage serves /compare/<handle>?p=<relative path>. Only allow-listed image types are sent,
// with a fixed Content-Type and a locked-down CSP, so a picked file can never run as a page.
func (r *Registry) ServeImage(w http.ResponseWriter, req *http.Request, id string) {
	p, err := r.ImagePath(id, req.URL.Query().Get("p"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", imageTypes[strings.ToLower(filepath.Ext(p))])
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("Cache-Control", "no-store")
	http.ServeFile(w, req, p)
}

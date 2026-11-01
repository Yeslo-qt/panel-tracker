// Package compare gives the UI read-only access to files and folders the user picked in native
// dialogs, and implements folder diffing. It never writes, moves or deletes anything.
package compare

import (
	"path/filepath"
	"strconv"
	"strings"
)

// Content kinds reported to the UI.
const (
	ContentText  = "text"
	ContentImage = "image"
	ContentOther = "other"
)

// imageTypes is the strict allow-list of formats served by ServeImage, with fixed Content-Types.
var imageTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
	".svg":  "image/svg+xml",
}

var textExts = toSet(
	".txt", ".md", ".markdown", ".rst", ".log", ".csv", ".tsv",
	".json", ".jsonc", ".xml", ".yaml", ".yml", ".toml", ".ini", ".cfg", ".conf", ".properties", ".env",
	".go", ".mod", ".sum", ".js", ".mjs", ".cjs", ".ts", ".jsx", ".tsx", ".vue", ".svelte",
	".py", ".rb", ".php", ".java", ".kt", ".cs", ".csproj", ".sln", ".fs", ".vb",
	".c", ".h", ".cpp", ".hpp", ".cc", ".rs", ".swift", ".dart", ".lua", ".pl", ".r",
	".sh", ".bash", ".ps1", ".psm1", ".bat", ".cmd", ".sql", ".proto", ".graphql",
	".html", ".htm", ".css", ".scss", ".less", ".gitignore", ".gitattributes", ".editorconfig",
	".inp", ".reg", ".tex", ".bib",
)

var textNames = toSet("makefile", "dockerfile", "license", "readme", "changelog", "authors", "codeowners")

func toSet(items ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, it := range items {
		out[it] = struct{}{}
	}
	return out
}

// ClassifyName guesses how a file should be compared from its name only.
func ClassifyName(name string) string {
	lower := strings.ToLower(name)
	ext := filepath.Ext(lower)
	if _, ok := imageTypes[ext]; ok {
		return ContentImage
	}
	if _, ok := textExts[ext]; ok {
		return ContentText
	}
	if _, ok := textNames[lower]; ok {
		return ContentText
	}
	return ContentOther
}

// DefaultIgnore lists names skipped while walking a project folder.
const DefaultIgnore = ".git,.svn,.hg,node_modules,__pycache__,.idea,.vs,.ds_store,thumbs.db,bin,obj"

// ParseNameSet turns "a, B ,c" into a lower-case set.
func ParseNameSet(csv string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, n := range strings.Split(csv, ",") {
		if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
			out[n] = struct{}{}
		}
	}
	return out
}

// Limits keep comparisons from freezing or exhausting the app.
type Limits struct {
	MaxTextBytes  int64               // per text file / pasted text
	MaxImageBytes int64               // per image
	MaxFiles      int                 // per folder walk
	MaxHandles    int                 // simultaneously remembered picks
	Ignore        map[string]struct{} // lower-case file/dir names skipped in folder walks
}

func DefaultLimits() Limits {
	return Limits{
		MaxTextBytes:  2 << 20,
		MaxImageBytes: 30 << 20,
		MaxFiles:      5000,
		MaxHandles:    32,
		Ignore:        ParseNameSet(DefaultIgnore),
	}
}

// LimitsView is what the UI needs to know.
type LimitsView struct {
	MaxTextBytes  int64 `json:"maxTextBytes"`
	MaxImageBytes int64 `json:"maxImageBytes"`
	MaxFiles      int   `json:"maxFiles"`
}

func human(n int64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return strconv.FormatFloat(float64(n)/float64(div), 'f', 1, 64) + " " + string("KMGTPE"[exp]) + "B"
}

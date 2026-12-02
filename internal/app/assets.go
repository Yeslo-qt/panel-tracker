package app

import (
	"net/http"
	"strings"

	"github.com/wailsapp/wails/v2/pkg/options/assetserver"

	"panel-tracker/internal/compare"
	"panel-tracker/internal/watcher"
)

// AssetMiddleware serves two read-only routes straight from disk:
//
//	/drawing/<PANEL_ID>        the first drawing file of a tracked panel (watcher index only)
//	/compare/<HANDLE>?p=<rel>  an image the user picked for comparison (allow-listed handles only)
//
// Neither route accepts a user-supplied path, and both share the UI's origin so canvas pixels stay readable.
func AssetMiddleware(watch *watcher.Service, cmp *compare.Registry) assetserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if id, ok := strings.CutPrefix(r.URL.Path, "/compare/"); ok {
				cmp.ServeImage(w, r, id)
				return
			}
			id, ok := strings.CutPrefix(r.URL.Path, "/drawing/")
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			files := watch.Files(strings.ToUpper(id))
			if len(files) == 0 {
				http.NotFound(w, r)
				return
			}
			h := w.Header()
			h.Set("Cache-Control", "no-store") // files change on disk (revisions)
			// A drawing is untrusted input from a shared folder. nosniff keeps a mislabelled
			// file from being treated as a page, and the sandboxed CSP stops scripts even when
			// the file is an SVG opened directly in the webview.
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
			http.ServeFile(w, r, files[0])
		})
	}
}

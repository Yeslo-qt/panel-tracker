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
			w.Header().Set("Cache-Control", "no-store") // files change on disk (revisions)
			http.ServeFile(w, r, files[0])
		})
	}
}

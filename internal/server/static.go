// static.go: the SPA static handler. Resolution order (the ARTEX-proven
// order — unit-tested before any page exists):
//
//  1. exact file            (_next/*, favicon.ico, …)
//  2. route dir → <p>/index.html   (Next trailingSlash static export)
//  3. <p>.html
//  4. SPA fallback → index.html    (client-side routing)
//
// The handler is mounted at "/" AFTER every /api route, and the /api/
// catch-all 404 above it guarantees the fallback never swallows an API or
// SSE path (TestMuxOrder pins both).
package server

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// builtInUI lives in webui_embed.go (embedui: the embedded webui/dist) or
// webui_stub.go (plain builds: a 404 stub).

// newUIHandler serves the SPA from an fs.FS with the resolution order above.
// Split from the embed so tests can pin the order with a fake FS.
func newUIHandler(root fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeErr(w, http.StatusMethodNotAllowed, "static UI is read-only")
			return
		}
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		for _, cand := range []string{p, p + "/index.html", p + ".html"} {
			if serveFileIfExists(w, r, root, cand) {
				return
			}
		}
		// SPA fallback (client-side routing owns unknown paths); when there
		// is no index.html at all (stubbed build), a plain 404.
		if serveFileIfExists(w, r, root, "index.html") {
			return
		}
		http.NotFound(w, r)
	})
}

// serveFileIfExists serves name from fsys when it exists as a regular file.
func serveFileIfExists(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	st, statErr := f.Stat()
	_ = f.Close()
	if statErr != nil || st.IsDir() {
		return false
	}
	http.ServeFileFS(w, r, fsys, name)
	return true
}

// stubUI answers 404 for every non-API path (plain builds ship no UI).
func stubUI() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
}

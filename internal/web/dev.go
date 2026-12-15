package web

import (
	"net/http"
	"net/http/httputil"
	"net/url"
)

// DevHandler is for UI work: it serves the dashboard files from dir on disk
// (so edits show on browser refresh) and forwards /api/ and /healthz to a
// running nasmon at upstream, e.g. the one on the NAS.
func DevHandler(dir string, upstream *url.URL) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	files := http.FileServer(http.Dir(dir))

	mux := http.NewServeMux()
	mux.Handle("GET /api/", proxy)
	mux.Handle("GET /healthz", proxy)
	mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store") // always the file as it is on disk now
		files.ServeHTTP(w, r)
	}))
	return headers(mux)
}

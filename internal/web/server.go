// Package web serves the dashboard and its JSON API.
package web

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/swanez/synology-nas-monitoring/internal/collector"
	"github.com/swanez/synology-nas-monitoring/internal/store"
)

//go:embed static
var staticFS embed.FS

var ranges = map[string]time.Duration{
	"1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour,
	"7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour,
}

type Server struct {
	col              *collector.Collector
	store            *store.Store
	log              *slog.Logger
	authUser, authPw string
}

func New(col *collector.Collector, st *store.Store, log *slog.Logger, authUser, authPw string) *Server {
	return &Server{col: col, store: st, log: log, authUser: authUser, authPw: authPw}
}

func (s *Server) Handler() http.Handler {
	static, _ := fs.Sub(staticFS, "static")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", s.status)
	mux.HandleFunc("GET /api/series", s.series)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.Handle("GET /", http.FileServerFS(static))

	var h http.Handler = mux
	if s.authUser != "" {
		h = s.basicAuth(h)
	}
	return headers(h)
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) basicAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(s.authUser)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(s.authPw)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="nasmon", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, s.col.Snapshot())
}

// series answers /api/series?range=24h&keys=cpu.user,cpu.system
func (s *Server) series(w http.ResponseWriter, r *http.Request) {
	rng, ok := ranges[r.URL.Query().Get("range")]
	if !ok {
		http.Error(w, "range must be one of 1h, 6h, 24h, 7d, 30d", http.StatusBadRequest)
		return
	}
	var keys []string
	for k := range strings.SplitSeq(r.URL.Query().Get("keys"), ",") {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 || len(keys) > 64 {
		http.Error(w, "give 1 to 64 keys", http.StatusBadRequest)
		return
	}
	to := time.Now()
	from := to.Add(-rng)
	step, data, err := s.store.Series(r.Context(), keys, from, to, 720)
	if err != nil {
		s.log.Error("series query", "err", err)
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"from": from.Unix(), "to": to.Unix(), "step": step, "series": data})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("encoding response", "err", err)
	}
}

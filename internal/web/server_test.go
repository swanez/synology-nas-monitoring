package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/swanez/synology-nas-monitoring/internal/collector"
	"github.com/swanez/synology-nas-monitoring/internal/config"
	"github.com/swanez/synology-nas-monitoring/internal/store"
)

func newServer(t *testing.T, user, pw string) *httptest.Server {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := &config.Config{ProcRoot: "/proc", NetInclude: regexp.MustCompile(`^eth\d+$`)}
	srv := httptest.NewServer(New(collector.New(cfg, st, log), st, log, user, pw).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestBasicAuth(t *testing.T) {
	srv := newServer(t, "admin", "pw")

	req, _ := http.NewRequest("GET", srv.URL+"/api/status", nil)
	if resp, _ := get(t, req); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no credentials: want 401, got %d", resp.StatusCode)
	}
	req.SetBasicAuth("admin", "wrong")
	if resp, _ := get(t, req); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong password: want 401, got %d", resp.StatusCode)
	}
	req.SetBasicAuth("admin", "pw")
	if resp, body := get(t, req); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"sources"`) {
		t.Errorf("good credentials: want 200 with a snapshot, got %d", resp.StatusCode)
	}

	health, _ := http.NewRequest("GET", srv.URL+"/healthz", nil)
	if resp, _ := get(t, health); resp.StatusCode != http.StatusOK {
		t.Errorf("/healthz must not need auth, got %d", resp.StatusCode)
	}
}

func TestSeriesValidationAndHeaders(t *testing.T) {
	srv := newServer(t, "", "")
	for _, q := range []string{"range=2h&keys=cpu.busy", "range=1h", "range=1h&keys=" + strings.Repeat("a,", 70)} {
		req, _ := http.NewRequest("GET", srv.URL+"/api/series?"+q, nil)
		if resp, _ := get(t, req); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", q, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest("GET", srv.URL+"/api/series?range=1h&keys=cpu.busy", nil)
	if resp, body := get(t, req); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"step"`) {
		t.Errorf("valid query: got %d %s", resp.StatusCode, body)
	}

	page, _ := http.NewRequest("GET", srv.URL+"/", nil)
	resp, body := get(t, page)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "app.js") {
		t.Errorf("index: got %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Error("missing CSP header")
	}
}

func TestDevHandler(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"from":"upstream","path":"` + r.URL.Path + `"}`))
	}))
	defer upstream.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(upstream.URL)
	srv := httptest.NewServer(DevHandler(dir, u))
	defer srv.Close()

	req, _ := http.NewRequest("GET", srv.URL+"/api/status", nil)
	if _, body := get(t, req); !strings.Contains(body, `"path":"/api/status"`) {
		t.Errorf("API not forwarded: %s", body)
	}
	// Files come from disk on every request: an edit shows without restarting.
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("v2"), 0o644)
	page, _ := http.NewRequest("GET", srv.URL+"/", nil)
	resp, body := get(t, page)
	if body != "v2" {
		t.Errorf("want the edited file, got %q", body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Content-Security-Policy") == "" {
		t.Error("dev pages need no-store and the production CSP")
	}
}

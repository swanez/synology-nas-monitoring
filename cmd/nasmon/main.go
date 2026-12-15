// Command nasmon collects Synology NAS metrics and serves a dashboard.
//
//	nasmon               run the collector and web server
//	nasmon dump          print the raw DSM API responses nasmon uses, then exit
//	nasmon healthcheck   exit 0 if the local server answers /healthz
//	nasmon dev           UI development: serve the dashboard files from disk,
//	                     with the API forwarded to a running nasmon (NASMON_DEV_API)
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/swanez/synology-nas-monitoring/internal/collector"
	"github.com/swanez/synology-nas-monitoring/internal/config"
	"github.com/swanez/synology-nas-monitoring/internal/dsm"
	"github.com/swanez/synology-nas-monitoring/internal/store"
	"github.com/swanez/synology-nas-monitoring/internal/web"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "dump":
			return dump(ctx, cfg)
		case "healthcheck":
			return healthcheck(cfg)
		case "dev":
			return dev(ctx, log)
		default:
			return fmt.Errorf("unknown command %q (want: dump, healthcheck, dev)", os.Args[1])
		}
	}

	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o755); err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	if !cfg.DSMEnabled() {
		log.Warn("DSM_USER/DSM_PASSWORD not set: showing host metrics only (no disks, volumes, containers)")
	}
	col := collector.New(cfg, st, log)
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           web.New(col, st, log, cfg.AuthUser, cfg.AuthPassword).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Bind first: a port already in use fails cleanly, before any collecting starts.
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}

	done := make(chan struct{})
	go func() {
		col.Run(ctx)
		close(done)
	}()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()

	log.Info("nasmon listening", "addr", cfg.Listen, "db", cfg.DBPath, "dsm", cfg.DSMEnabled())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		stop() // stop the collector before the deferred store.Close
		<-done
		return err
	}
	<-done
	return nil
}

// healthcheck probes the running server, for the container HEALTHCHECK
// (the image has no curl or wget).
func healthcheck(cfg *config.Config) error {
	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", resp.Status)
	}
	return nil
}

// dev serves the UI files from disk and forwards the API to another nasmon,
// so UI changes show on a browser refresh, with the NAS's real data.
func dev(ctx context.Context, log *slog.Logger) error {
	api := os.Getenv("NASMON_DEV_API")
	if api == "" {
		return errors.New("set NASMON_DEV_API to a running nasmon, e.g. NASMON_DEV_API=http://192.168.1.5:8080")
	}
	upstream, err := url.Parse(api)
	if err != nil || upstream.Scheme == "" || upstream.Host == "" {
		return fmt.Errorf("NASMON_DEV_API %q is not a URL like http://host:8080", api)
	}
	dir := cmp.Or(os.Getenv("NASMON_WEB_DIR"), "internal/web/static")
	if _, err := os.Stat(filepath.Join(dir, "index.html")); err != nil {
		return fmt.Errorf("no index.html in %s: run from the repository root or set NASMON_WEB_DIR", dir)
	}
	listen := cmp.Or(os.Getenv("NASMON_DEV_LISTEN"), "127.0.0.1:8090")

	srv := &http.Server{Addr: listen, Handler: web.DevHandler(dir, upstream), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	log.Info("nasmon dev: edit files and refresh the browser", "open", "http://"+listen, "files", dir, "api", upstream.String())
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func dump(ctx context.Context, cfg *config.Config) error {
	if !cfg.DSMEnabled() {
		return errors.New("dump needs DSM_USER and DSM_PASSWORD")
	}
	c := dsm.New(cfg.DSMURL, cfg.DSMUser, cfg.DSMPassword, cfg.DSMInsecureTLS)
	defer c.Logout(context.Background())
	out, err := json.MarshalIndent(c.Dump(ctx), "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	return nil
}

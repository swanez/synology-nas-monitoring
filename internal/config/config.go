// Package config reads nasmon's settings from environment variables.
package config

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Listen   string // HTTP listen address, e.g. ":8080"
	DBPath   string // SQLite file
	ProcRoot string // where the host's /proc is visible

	HostInterval   time.Duration // /proc sampling period
	DSMInterval    time.Duration // DSM API polling period (system, storage, containers)
	UpdateInterval time.Duration // DSM update check period

	DSMURL         string
	DSMUser        string
	DSMPassword    string
	DSMInsecureTLS bool

	NetInclude *regexp.Regexp // network interfaces to record

	AuthUser     string // optional HTTP basic auth for the dashboard
	AuthPassword string
}

func Load() (*Config, error) {
	c := &Config{
		Listen:         env("NASMON_LISTEN", ":8080"),
		DBPath:         env("NASMON_DB", "/data/nasmon.db"),
		ProcRoot:       env("NASMON_PROC", "/proc"),
		DSMURL:         strings.TrimRight(env("DSM_URL", "http://127.0.0.1:5000"), "/"),
		DSMUser:        os.Getenv("DSM_USER"),
		AuthUser:       os.Getenv("NASMON_AUTH_USER"),
		AuthPassword:   os.Getenv("NASMON_AUTH_PASSWORD"),
		DSMInsecureTLS: envBool("DSM_INSECURE_TLS"),
	}

	var err error
	if c.DSMPassword, err = secret("DSM_PASSWORD"); err != nil {
		return nil, err
	}
	if c.HostInterval, err = envDuration("NASMON_HOST_INTERVAL", 15*time.Second); err != nil {
		return nil, err
	}
	if c.DSMInterval, err = envDuration("NASMON_DSM_INTERVAL", 60*time.Second); err != nil {
		return nil, err
	}
	if c.UpdateInterval, err = envDuration("NASMON_UPDATE_INTERVAL", 6*time.Hour); err != nil {
		return nil, err
	}
	if c.NetInclude, err = regexp.Compile(env("NASMON_NET_INCLUDE", `^(eth\d+|bond\d+|ovs_eth\d+|ovs_bond\d+)$`)); err != nil {
		return nil, fmt.Errorf("NASMON_NET_INCLUDE: %w", err)
	}
	if c.HostInterval < time.Second {
		return nil, fmt.Errorf("NASMON_HOST_INTERVAL must be at least 1s")
	}
	return c, nil
}

// DSMEnabled reports whether DSM API credentials were given.
func (c *Config) DSMEnabled() bool { return c.DSMUser != "" && c.DSMPassword != "" }

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string) bool {
	b, _ := strconv.ParseBool(os.Getenv(key))
	return b
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

// secret reads KEY, or the file named by KEY_FILE (for Docker secrets).
func secret(key string) (string, error) {
	if f := os.Getenv(key + "_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("%s_FILE: %w", key, err)
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return os.Getenv(key), nil
}

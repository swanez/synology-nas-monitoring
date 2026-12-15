// Package dsm talks to the Synology DSM Web API.
package dsm

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type apiInfo struct {
	Path       string `json:"path"`
	MinVersion int    `json:"minVersion"`
	MaxVersion int    `json:"maxVersion"`
}

// Client is a DSM Web API client with one login session.
type Client struct {
	base, user, pass string
	http             *http.Client

	mu   sync.Mutex
	sid  string
	apis map[string]apiInfo
}

// APIError is an error code returned by DSM.
type APIError struct {
	API  string
	Code int
}

func (e *APIError) Error() string {
	msg := errorText[e.Code]
	if strings.HasPrefix(e.API, "SYNO.API.Auth") {
		if m, ok := authErrorText[e.Code]; ok {
			msg = m
		}
	}
	if msg == "" {
		msg = "unknown error"
	}
	return fmt.Sprintf("%s: DSM error %d (%s)", e.API, e.Code, msg)
}

var errorText = map[int]string{
	100: "unknown error", 101: "missing or invalid parameter", 102: "API does not exist",
	103: "method does not exist", 104: "version not supported", 105: "permission denied (the DSM account needs admin rights)",
	106: "session timed out", 107: "session interrupted by duplicate login", 119: "session ID not found",
}

var authErrorText = map[int]string{
	400: "wrong account or password", 401: "account disabled", 402: "permission denied",
	403: "2-factor authentication required: use an account without 2FA", 404: "2-factor authentication failed",
	406: "2-factor authentication is enforced for this account", 407: "IP address blocked by DSM auto-block",
	408: "password expired", 409: "password expired", 410: "password must be changed",
}

func New(baseURL, user, pass string, insecureTLS bool) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if insecureTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // DSM's default certificate is self-signed
	}
	return &Client{
		base: baseURL, user: user, pass: pass,
		http: &http.Client{Timeout: 30 * time.Second, Transport: tr},
	}
}

type envelope struct {
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code int `json:"code"`
	} `json:"error"`
}

func (c *Client) post(ctx context.Context, path string, form url.Values) (json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/webapi/"+path, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %s", form.Get("api"), resp.Status)
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("%s: decoding response: %w", form.Get("api"), err)
	}
	if !env.Success {
		code := 100
		if env.Error != nil {
			code = env.Error.Code
		}
		return nil, &APIError{API: form.Get("api"), Code: code}
	}
	return env.Data, nil
}

// discover loads the list of APIs and their CGI paths. Needs no login.
func (c *Client) discover(ctx context.Context) error {
	if c.apis != nil {
		return nil
	}
	data, err := c.post(ctx, "query.cgi", url.Values{
		"api": {"SYNO.API.Info"}, "version": {"1"}, "method": {"query"}, "query": {"all"},
	})
	if err != nil {
		return err
	}
	apis := map[string]apiInfo{}
	if err := json.Unmarshal(data, &apis); err != nil {
		return fmt.Errorf("SYNO.API.Info: %w", err)
	}
	c.apis = apis
	return nil
}

func (c *Client) login(ctx context.Context) error {
	auth, ok := c.apis["SYNO.API.Auth"]
	if !ok {
		return errors.New("DSM does not offer SYNO.API.Auth")
	}
	data, err := c.post(ctx, auth.Path, url.Values{
		"api": {"SYNO.API.Auth"}, "version": {strconv.Itoa(min(auth.MaxVersion, 6))}, "method": {"login"},
		"account": {c.user}, "passwd": {c.pass}, "session": {"nasmon"}, "format": {"sid"},
	})
	if err != nil {
		return err
	}
	var r struct {
		SID string `json:"sid"`
	}
	if err := json.Unmarshal(data, &r); err != nil || r.SID == "" {
		return errors.New("SYNO.API.Auth: login returned no session ID")
	}
	c.sid = r.SID
	return nil
}

// Logout ends the session. Errors are ignored: the session expires anyway.
func (c *Client) Logout(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sid == "" || c.apis == nil {
		return
	}
	_, _ = c.post(ctx, c.apis["SYNO.API.Auth"].Path, url.Values{
		"api": {"SYNO.API.Auth"}, "version": {"6"}, "method": {"logout"}, "session": {"nasmon"}, "_sid": {c.sid},
	})
	c.sid = ""
}

// Has reports whether DSM offers the named API (for optional packages).
func (c *Client) Has(ctx context.Context, api string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.discover(ctx); err != nil {
		return false
	}
	_, ok := c.apis[api]
	return ok
}

// Call runs api/method at the given version. params values are sent as
// given: for JSON-format APIs, string arguments must be JSON-quoted.
func (c *Client) Call(ctx context.Context, api string, version int, method string, params map[string]string) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.discover(ctx); err != nil {
		return nil, err
	}
	info, ok := c.apis[api]
	if !ok {
		return nil, fmt.Errorf("%s: not available on this NAS (package not installed?)", api)
	}
	if version > info.MaxVersion {
		version = info.MaxVersion
	}
	for attempt := 0; ; attempt++ {
		if c.sid == "" {
			if err := c.login(ctx); err != nil {
				return nil, err
			}
		}
		form := url.Values{"api": {api}, "version": {strconv.Itoa(version)}, "method": {method}, "_sid": {c.sid}}
		for k, v := range params {
			form.Set(k, v)
		}
		data, err := c.post(ctx, info.Path, form)
		var apiErr *APIError
		if attempt == 0 && errors.As(err, &apiErr) && (apiErr.Code == 106 || apiErr.Code == 107 || apiErr.Code == 119) {
			c.sid = "" // session expired: log in again once
			continue
		}
		return data, err
	}
}

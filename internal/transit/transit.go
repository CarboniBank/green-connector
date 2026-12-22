// Package transit is the gateway's client of one Vault Transit instance — HashiCorp Vault or OpenBao, whose HTTP API
// is the same for the two calls used here: the AppRole login and `sign` on one key at its pinned version (A6 §1.4).
//
// THE CLIENT LOGS IN AS ITS PROCESS'S OWN APPROLE AND NOTHING ELSE. The policy on that identity is the control: its
// only permission is `sign` on the operator's own key, so the process holds no private key material and reads none.
//
// It speaks plain net/http and JSON: a vendored Vault SDK would put a second, larger dependency tree under the
// custody boundary for two endpoints.
package transit

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CarboniBank/green-connector/keyref"
)

// Config is one instance as the process reaches it.
type Config struct {
	// Name is the instance's name, as the key locator states it.
	Name string
	// Addr is the API base, e.g. https://vault.example:8200.
	Addr string
	// RoleID and SecretID are the process's AppRole.
	RoleID, SecretID string
	// CAFile, when set, is the PEM bundle the instance's TLS certificate chains to.
	CAFile string
	// Mount is the Transit mount path; empty means `transit`.
	Mount string
}

// Client is one authenticated identity on one instance.
type Client struct {
	cfg  Config
	http *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// maxConns is the transport's per-host bound: as many idle connections as it may open, rather than Go's default two,
// so calls in flight together reuse connections instead of closing one per call.
const maxConns = 64

// New builds a client; it does not log in until the first call.
func New(cfg Config) (*Client, error) {
	if cfg.Name == "" || cfg.Addr == "" {
		return nil, errors.New("vault: an instance needs its name and address")
	}
	u, err := url.Parse(cfg.Addr)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("vault: %s address %q is not an http(s) URL", cfg.Name, cfg.Addr)
	}
	if cfg.RoleID == "" || cfg.SecretID == "" {
		return nil, fmt.Errorf("vault: %s needs an AppRole role_id and secret_id", cfg.Name)
	}
	if cfg.Mount == "" {
		cfg.Mount = "transit"
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("vault: the default HTTP transport is not an *http.Transport")
	}
	tr := base.Clone()
	tr.MaxIdleConnsPerHost = maxConns
	tr.MaxConnsPerHost = maxConns
	if tr.MaxIdleConns < maxConns {
		tr.MaxIdleConns = maxConns
	}
	tr.IdleConnTimeout = 90 * time.Second
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("vault: %s CA file: %w", cfg.Name, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("vault: %s CA file %s holds no PEM certificate", cfg.Name, cfg.CAFile)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &Client{cfg: cfg, http: &http.Client{Transport: tr, Timeout: 30 * time.Second}}, nil
}

// Error is an answer Vault gave with a status outside 2xx.
type Error struct {
	Status int
	Path   string
	Errors []string
}

func (e *Error) Error() string {
	return fmt.Sprintf("vault: %s answered %d: %s", e.Path, e.Status, strings.Join(e.Errors, "; "))
}

// login takes a token for the AppRole. Called with c.mu held.
func (c *Client) login(ctx context.Context) error {
	var out struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	if err := c.raw(ctx, http.MethodPost, "auth/approle/login", "", map[string]string{
		"role_id": c.cfg.RoleID, "secret_id": c.cfg.SecretID}, &out); err != nil {
		return fmt.Errorf("vault: %s AppRole login: %w", c.cfg.Name, err)
	}
	if out.Auth.ClientToken == "" {
		return fmt.Errorf("vault: %s AppRole login returned no token", c.cfg.Name)
	}
	c.token = out.Auth.ClientToken
	ttl := time.Duration(out.Auth.LeaseDuration) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	// Renewed by a fresh login a fifth of the way before expiry, never by extending a token: a secret_id is the
	// identity, and a token that outlives it would be an identity nobody can revoke by revoking the secret_id.
	c.expires = time.Now().Add(ttl - ttl/5)
	return nil
}

func (c *Client) currentToken(ctx context.Context, force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if force || c.token == "" || time.Now().After(c.expires) {
		if err := c.login(ctx); err != nil {
			return "", err
		}
	}
	return c.token, nil
}

// do calls path under the client's identity. A 403 is retried once after a fresh login, because an expired token
// and a denied capability answer alike; a second 403 is the answer.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	tok, err := c.currentToken(ctx, false)
	if err != nil {
		return err
	}
	err = c.raw(ctx, method, path, tok, body, out)
	var ve *Error
	if errors.As(err, &ve) && ve.Status == http.StatusForbidden {
		if tok, err = c.currentToken(ctx, true); err != nil {
			return err
		}
		return c.raw(ctx, method, path, tok, body, out)
	}
	return err
}

func (c *Client) raw(ctx context.Context, method, path, token string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.cfg.Addr, "/")+"/v1/"+path, rd)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("vault: %s %s: %w", c.cfg.Name, path, err)
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	cerr := resp.Body.Close()
	if rerr != nil {
		return fmt.Errorf("vault: %s %s: reading the answer: %w", c.cfg.Name, path, rerr)
	}
	if cerr != nil {
		return fmt.Errorf("vault: %s %s: closing the answer: %w", c.cfg.Name, path, cerr)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Errors []string `json:"errors"`
		}
		if json.Unmarshal(raw, &e) != nil || len(e.Errors) == 0 {
			e.Errors = []string{strings.TrimSpace(string(raw))}
		}
		return &Error{Status: resp.StatusCode, Path: path, Errors: e.Errors}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("vault: %s %s: the answer is not JSON: %w", c.cfg.Name, path, err)
		}
	}
	return nil
}

const sigPrefix = "vault:v"

// sign asks Transit to sign msg with key at the pinned version, and holds the answer to that version.
func (c *Client) sign(ctx context.Context, key string, version int, msg []byte) ([]byte, error) {
	if version < 1 {
		return nil, fmt.Errorf("vault: %s/%s: a signing key version is pinned in configuration, never latest", c.cfg.Name, key)
	}
	var out struct {
		Data struct {
			Signature  string `json:"signature"`
			KeyVersion int    `json:"key_version"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodPost, c.cfg.Mount+"/sign/"+key, map[string]any{
		"input": base64.StdEncoding.EncodeToString(msg), "key_version": version}, &out); err != nil {
		return nil, err
	}
	sig, v, err := parseValue(out.Data.Signature)
	if err != nil {
		return nil, fmt.Errorf("vault: %s/%s signature: %w", c.cfg.Name, key, err)
	}
	if v != version || out.Data.KeyVersion != version {
		return nil, fmt.Errorf("vault: %s/%s signed at version %d, not the pinned %d", c.cfg.Name, key, v, version)
	}
	return sig, nil
}

// parseValue reads Transit's `vault:vN:<base64>` form.
func parseValue(s string) ([]byte, int, error) {
	if !strings.HasPrefix(s, sigPrefix) {
		return nil, 0, fmt.Errorf("%q is not in Transit's vault:vN: form", s)
	}
	rest := s[len(sigPrefix):]
	i := strings.IndexByte(rest, ':')
	if i < 1 {
		return nil, 0, fmt.Errorf("%q names no key version", s)
	}
	v, err := strconv.Atoi(rest[:i])
	if err != nil || v < 1 {
		return nil, 0, fmt.Errorf("%q names no key version", s)
	}
	b, err := base64.StdEncoding.DecodeString(rest[i+1:])
	if err != nil {
		return nil, 0, fmt.Errorf("%q is not base64 after its version", s)
	}
	return b, v, nil
}

// SignRef signs msg with the key r names at its pinned version, on this client's instance and mount only: a locator
// naming another instance or mount is refused before any call, so a locator cannot steer an identity onto a key its
// role was never meant to reach. The signature is returned unverified — the caller holds it to the operator's
// registered public key, because a sign-only identity cannot read its key.
func (c *Client) SignRef(ctx context.Context, r keyref.TransitRef, msg []byte) ([]byte, error) {
	if r.Instance != c.cfg.Name || r.Mount != c.cfg.Mount {
		return nil, fmt.Errorf("vault: %s names %s/%s; this identity signs on %s/%s only", r, r.Instance, r.Mount,
			c.cfg.Name, c.cfg.Mount)
	}
	return c.sign(ctx, r.Key, r.Version, msg)
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"github.com/CarboniBank/green-connector/window"
)

// schemesPath is the public read the gateway takes the late-issuance window from (A4 §4.5, §5.5).
const schemesPath = "/v1/public/schemes"

// schemesURL refuses a URL that is not the registry's public scheme read: https, or plain http to a loopback address
// only — the gateway beside the registry on the demo instance reads it there, and a window read off the network in
// the clear could be widened or narrowed by anyone on the path.
func schemesURL(raw string) error {
	u, err := neturl.Parse(raw)
	ok := err == nil && u.Host != "" && u.Path == schemesPath && u.RawQuery == "" && u.User == nil
	if ok && u.Scheme == "http" {
		ip := net.ParseIP(u.Hostname())
		ok = ip != nil && ip.IsLoopback()
	} else if ok {
		ok = u.Scheme == "https"
	}
	if !ok {
		return fmt.Errorf("-schemes-url %q is not the registry's scheme read: want https://<registry host>%s, or "+
			"http to a loopback address (A4 §4.5, §5.5)", raw, schemesPath)
	}
	return nil
}

// errSchemeTransient marks a scheme read the registry did not answer, or answered 429 or 5xx: the run ends as a
// transient fault does, and the next run reads it again (A4 §5.5).
var errSchemeTransient = errors.New("the registry did not answer the scheme read")

// schemeGet is one GET of the scheme read: the status and the body, or the transport's error.
type schemeGet func(url string) (status int, body []byte, err error)

func httpSchemeGet(client *http.Client) schemeGet {
	return func(url string) (status int, raw []byte, err error) {
		resp, err := client.Get(url)
		if err != nil {
			return 0, nil, err
		}
		defer func() {
			if cerr := resp.Body.Close(); cerr != nil && err == nil {
				status, raw, err = 0, nil, fmt.Errorf("closing the scheme read's answer: %w", cerr)
			}
		}()
		if raw, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20)); err != nil {
			return 0, nil, fmt.Errorf("reading the scheme read's answer: %w", err)
		}
		return resp.StatusCode, raw, nil
	}
}

// defaultSchemeClient reads the public route over the system's roots: the registry's public certificate is the
// edge's, never the meter door's private CA.
func defaultSchemeClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // a redirect is not the scheme read's answer
	}}
}

// schemeRead is what a run takes from GET /v1/public/schemes: the scheme's late-issuance window, and the network the
// registry anchors to (A4 §4.5).
type schemeRead struct {
	windowDays int
	network    string
}

// readScheme reads GET /v1/public/schemes once: the one scheme's `late_issuance_window_days` from its
// policy_version.params (A4 §4.5), judged by the parser the registry itself uses (the window package), so the gateway
// backfills exactly as far as the door accepts (BR-DEV-04, A4 §5.5); and the registry's `network`, which the run holds
// its -network to (decision-log E293).
func readScheme(get schemeGet, url string) (schemeRead, error) {
	status, body, err := get(url)
	if err != nil {
		return schemeRead{}, fmt.Errorf("%w: %s: %v", errSchemeTransient, url, err)
	}
	if status == http.StatusTooManyRequests || status >= 500 {
		return schemeRead{}, fmt.Errorf("%w: %s answered %d", errSchemeTransient, url, status)
	}
	if status != http.StatusOK {
		return schemeRead{}, fmt.Errorf("the scheme read %s answered %d, want 200 (A4 §4.5)", url, status)
	}
	var doc struct {
		Network string `json:"network"`
		Data    []struct {
			SchemeID      string `json:"scheme_id"`
			PolicyVersion *struct {
				Version string          `json:"version"`
				Params  json.RawMessage `json:"params"`
			} `json:"policy_version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return schemeRead{}, fmt.Errorf("the scheme read %s is not A4 §4.5's body: %w", url, err)
	}
	// The registry runs the single Config-1 scheme (ADR-003): a second row is not a choice the gateway may make.
	if len(doc.Data) != 1 {
		return schemeRead{}, fmt.Errorf("the scheme read %s states %d schemes, want exactly one (ADR-003)", url, len(doc.Data))
	}
	pv := doc.Data[0].PolicyVersion
	if pv == nil || len(pv.Params) == 0 {
		return schemeRead{}, fmt.Errorf("the scheme read %s states no policy version in force for %s", url, doc.Data[0].SchemeID)
	}
	days, err := window.Days(pv.Params)
	if err != nil {
		return schemeRead{}, fmt.Errorf("the scheme read %s: policy version %s: %w", url, pv.Version, err)
	}
	return schemeRead{windowDays: days, network: doc.Network}, nil
}

// sameNetwork refuses a run whose expected network is not the one the registry states, or whose read states none: the
// stand-ins' mainnet refusal then rests on the registry's network, never on the flag alone (A4 §5.5; decision-log E293).
func sameNetwork(expected, reported, url string) error {
	if reported == "" {
		return fmt.Errorf("the scheme read %s states no network, so the gateway cannot hold -network %q to the "+
			"registry's (A4 §4.5, §5.5)", url, expected)
	}
	if !strings.EqualFold(expected, reported) {
		return fmt.Errorf("-network %q, but the registry at %s anchors to %q: nothing is sent (A4 §5.5, decision-log "+
			"E293)", expected, url, reported)
	}
	return nil
}

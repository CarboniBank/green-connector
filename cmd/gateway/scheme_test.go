package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// THE BACKFILL WINDOW IS THE SCHEME'S, READ EVERY RUN (A4 §5.5, BR-DEV-04): the door judges every interval by the
// scheme's `late_issuance_window_days` as it stands, so a cut to 14 days has the next run start 14 days back — never
// at a configured 30, whose extra days the door would refuse READING_PAST_WINDOW — and a cut to 60 has it send the
// hours a configured 30 would leave unsent. The read happens on every run: the second run, after the cut, uses the new
// value without any restart or flag.
func TestTheWindowIsTheSchemesReadOnEveryRun(t *testing.T) {
	for _, c := range []struct {
		days      int
		wantFirst time.Time
	}{
		// 32 days and 30 minutes after the origin: the floor is the window's, plus the margin, rounded up to an hour.
		{14, time.Date(2026, 11, 21, 7, 0, 0, 0, time.UTC)},
		{30, time.Date(2026, 11, 5, 7, 0, 0, 0, time.UTC)},
		// A window wider than the source: the source's first interval bounds it.
		{60, time.Date(2026, 11, 3, 6, 0, 0, 0, time.UTC)},
	} {
		r := newRig(t)
		r.now = time.Date(2026, 12, 5, 6, 30, 0, 0, time.UTC)
		r.scheme.body = schemesBody(c.days)
		if code, err := r.run(); code != exitOK || err != nil {
			t.Fatalf("window %d: the run answered %d %v\n%s", c.days, code, err, r.log.String())
			return
		}
		j := r.journal()
		if len(j) == 0 || j[0].PeriodStart != c.wantFirst.Format(time.RFC3339) {
			t.Fatalf("window %d: the oldest hour sent is %v, want %s", c.days, j[0].PeriodStart, c.wantFirst.Format(time.RFC3339))
			return
		}
		if !strings.Contains(r.log.String(), `"window_days":`+strconv.Itoa(c.days)) {
			t.Errorf("window %d: the startup line does not name the scheme's window:\n%s", c.days, r.log.String())
		}
	}

	// A cut between two runs binds the second: the 60-day scheme's run sends back to the origin, then the next run under
	// a scheme cut to 2 days sends nothing older than its floor. (A window of 1 day admits no period at all: every
	// period is longer than the window less one day, which the start refuses — A4 §5.5.)
	r := newRig(t)
	r.now = time.Date(2026, 11, 5, 6, 30, 0, 0, time.UTC)
	r.scheme.body = schemesBody(60)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("answered %d %v", code, err)
		return
	}
	if err := os.Remove(filepath.Join(r.dir, "state", "journal.jsonl")); err != nil {
		t.Fatal(err)
		return
	}
	r.door.periods = nil
	r.now = r.now.Add(time.Hour)
	r.scheme.body = schemesBody(2)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("answered %d %v", code, err)
		return
	}
	floor := r.now.Add(-48 * time.Hour)
	for _, e := range r.journal() {
		if start, err := time.Parse(time.RFC3339, e.PeriodStart); err != nil || start.Before(floor) {
			t.Fatalf("after the cut to two days the run sent %s, older than the floor %s", e.PeriodStart, floor.Format(time.RFC3339))
			return
		}
	}
	if r.scheme.gets != 2 {
		t.Fatalf("the scheme was read %d time(s) over two runs, want once each", r.scheme.gets)
	}
}

// A RUN THAT CANNOT READ THE WINDOW SENDS NOTHING (A4 §5.5): an unanswered read, a 429 or a 5xx ends the run as a
// transient fault does, exit 3, and the next run reads it again; a body that does not state exactly one scheme with
// the parameter an integer of at least 1 — or any other status — is a fault, exit 1. In every case nothing is posted
// and nothing journalled.
func TestARunThatCannotReadTheWindowSendsNothing(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		err    error
		want   int
	}{
		"no answer":           {0, "", errors.New("connection refused"), exitTransient},
		"back-pressure":       {429, "", nil, exitTransient},
		"a server fault":      {503, "", nil, exitTransient},
		"an unimplemented":    {501, "", nil, exitTransient},
		"a redirect":          {301, "", nil, exitFault},
		"not found":           {404, `{"error_code":"NOT_FOUND"}`, nil, exitFault},
		"not JSON":            {200, "<html>", nil, exitFault},
		"no scheme":           {200, `{"data":[],"next_cursor":null}`, nil, exitFault},
		"two schemes":         {200, `{"data":[{"scheme_id":"A","policy_version":{"params":{"late_issuance_window_days":30}}},{"scheme_id":"B","policy_version":{"params":{"late_issuance_window_days":30}}}]}`, nil, exitFault},
		"no version in force": {200, `{"data":[{"scheme_id":"A","policy_version":null}]}`, nil, exitFault},
		"the key absent":      {200, `{"data":[{"scheme_id":"A","policy_version":{"params":{"expiry_months":12}}}]}`, nil, exitFault},
		"a window of zero":    {200, schemesBody(0), nil, exitFault},
		"a window as text":    {200, `{"data":[{"scheme_id":"A","policy_version":{"params":{"late_issuance_window_days":"30"}}}]}`, nil, exitFault},
	} {
		r := newRig(t)
		r.now = time.Date(2026, 11, 3, 8, 10, 0, 0, time.UTC)
		r.scheme.status, r.scheme.body, r.scheme.err = c.status, c.body, c.err
		code, err := r.run()
		if code != c.want || err == nil {
			t.Errorf("%s: answered %d %v, want exit %d", name, code, err, c.want)
		}
		if r.door.posts != 0 {
			t.Errorf("%s: %d post(s) reached the door with no window read", name, r.door.posts)
		}
		if _, err := os.Stat(filepath.Join(r.dir, "state", "journal.jsonl")); err == nil {
			t.Errorf("%s: a journal was written with no window read", name)
		}
	}
}

// THE SCHEME READ IS THE PUBLIC ROUTE AND NOTHING ELSE, in the clear only on loopback: a window read off the network
// in the clear could be moved by anyone on the path.
func TestTheSchemeReadIsThePublicRouteOnly(t *testing.T) {
	for _, ok := range []string{
		"https://api.pilot.example/v1/public/schemes", "http://127.0.0.1:8080/v1/public/schemes",
		"http://[::1]:8080/v1/public/schemes",
	} {
		if err := schemesURL(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "http://api.pilot.example/v1/public/schemes", "http://10.0.0.5:8080/v1/public/schemes",
		"http://localhost:8080/v1/public/schemes", "https://api.pilot.example/v1/schemes",
		"https://api.pilot.example/v1/public/schemes?limit=1", "https://u:p@api.pilot.example/v1/public/schemes",
		"ftp://api.pilot.example/v1/public/schemes",
	} {
		if err := schemesURL(bad); err == nil {
			t.Errorf("%q admitted as the scheme read", bad)
		}
	}
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC)
	if code, err := r.run("-schemes-url", "http://api.pilot.example/v1/public/schemes"); code != exitFault ||
		err == nil || r.scheme.gets != 0 {
		t.Fatalf("a scheme read in the clear off loopback answered %d %v after %d read(s)", code, err, r.scheme.gets)
	}
	if code, err := r.run("-window-days", "30"); code != exitFault || err == nil {
		t.Fatalf("-window-days answered %d %v: a configured window is no longer a flag", code, err)
	}
}

// The real read, over HTTP, against A4 §4.5's body as a registry serves it — and a redirect is not followed.
func TestTheSchemeReadOverHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case schemesPath:
			if _, err := w.Write([]byte(schemesBody(21))); err != nil {
				t.Error(err)
			}
		default:
			http.Redirect(w, req, schemesPath, http.StatusFound)
		}
	}))
	defer srv.Close()
	get := httpSchemeGet(defaultSchemeClient())
	if sch, err := readScheme(get, srv.URL+schemesPath); err != nil || sch.windowDays != 21 || sch.network != "testnet" {
		t.Fatalf("read %+v %v, want 21 days on testnet", sch, err)
	}
	if _, err := readScheme(get, srv.URL+"/elsewhere"); err == nil || errors.Is(err, errSchemeTransient) {
		t.Fatalf("a redirect answered %v, want a fault", err)
	}
	srv.Close()
	if _, err := readScheme(get, srv.URL+schemesPath); !errors.Is(err, errSchemeTransient) {
		t.Fatalf("an unanswered read answered %v, want transient", err)
	}
}

// AN ANSWER THE DOOR'S CONTRACT DOES NOT GIVE IS NEITHER REFUSED NOR RETRIED (A4 §5.5): a 1xx, a 3xx, a 2xx other than
// 200/201/202, a 5xx other than 500/502/503/504 judges nothing about the bytes. It is journalled UNEXPECTED after one
// attempt, the run stops there with exit 1, which pages, and the next run sends the hour again — without
// -retry-refused, because nothing refused it.
func TestAnAnswerOutsideTheContractIsNeitherRefusedNorRetried(t *testing.T) {
	for _, status := range []int{100, 204, 206, 301, 302, 307, 308, 501, 505, 507, 511, 599} {
		r := newRig(t)
		r.now = time.Date(2026, 11, 3, 8, 10, 0, 0, time.UTC) // two hours, two meters
		r.door.faults = []answer{{status: status}}
		code, err := r.run()
		if code != exitFault || err == nil {
			t.Errorf("%d: answered %d %v, want exit 1", status, code, err)
			continue
		}
		if r.door.posts != 1 || len(r.slept) != 0 {
			t.Errorf("%d: %d post(s) and waits %v, want one attempt and nothing past it", status, r.door.posts, r.slept)
		}
		j := r.journal()
		if len(j) != 1 || j[0].Outcome != outcomeUnexpected || j[0].HTTPStatus != status {
			t.Errorf("%d: the journal holds %+v, want one UNEXPECTED entry", status, j)
			continue
		}
		if !strings.Contains(r.log.String(), `"level":"WARN","msg":"batch unexpected"`) {
			t.Errorf("%d: the answer is not logged as a WARN:\n%s", status, r.log.String())
		}
		if code, err := r.run(); code != exitOK || err != nil || len(r.door.held) != 4 {
			t.Errorf("%d: the next run answered %d %v with %d held, want all four sent without -retry-refused",
				status, code, err, len(r.door.held))
		}
	}
}

// THE NETWORK IS THE REGISTRY'S, NOT THE FLAG'S (A4 §4.5, §5.5; decision-log E293): the scheme read states the network
// the registry anchors to, and a run whose -network differs from it, or whose read states none, sends nothing and ends
// as a fault — so a gateway started with -network testnet against a mainnet registry cannot pass its own stand-in gate.
func TestTheNetworkIsTheRegistrysNotTheFlags(t *testing.T) {
	withNetwork := func(network string) string {
		b := schemesBody(30)
		return strings.TrimSuffix(strings.TrimSpace(b), "}") + `,"network":"` + network + `"}`
	}
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"the registry is on mainnet":    {withNetwork("mainnet"), exitFault},
		"the registry is on the mock":   {withNetwork("mock"), exitFault},
		"the read states no network":    {schemesBodyNoNetwork(30), exitFault},
		"the read states the empty one": {withNetwork(""), exitFault},
		"the registry is on testnet":    {withNetwork("testnet"), exitOK},
	} {
		r := newRig(t)
		r.now = time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
		r.scheme.body = c.body
		code, err := r.run()
		if code != c.want {
			t.Errorf("%s: the run answered %d %v, want %d", name, code, err, c.want)
			continue
		}
		if c.want == exitFault {
			if len(r.door.periods) != 0 {
				t.Errorf("%s: %d batch(es) were sent", name, len(r.door.periods))
			}
			if err == nil || !strings.Contains(err.Error(), "network") {
				t.Errorf("%s: the refusal does not name the network: %v", name, err)
			}
		}
	}
}

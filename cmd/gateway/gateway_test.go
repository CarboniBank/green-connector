package main

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CarboniBank/green-connector/batch"
	"github.com/CarboniBank/green-connector/opsign"
	"github.com/CarboniBank/green-connector/standin"
	"github.com/CarboniBank/green-verifier/multibase"
)

// fakeDoor is the meter door as a gateway meets it: it decodes with the door's own decoder, verifies the operator's
// signature over the head A2 §3.1 defines and holds the head to the readings, answers a new signed subset 202 and a resubmission 200 with the original
// id (A4 §5.1), and — when told to — answers a period with a refusal or a run of transient faults.
type fakeDoor struct {
	t       *testing.T
	pub     ed25519.PublicKey
	held    map[string]string // the door's retry hash → ingest_batch_id
	periods []string          // every period accepted or re-answered, in order: "meter/dir start..end"
	posts   int
	refuse  map[string]string     // period_start → error_code, answered 422
	faults  []answer              // answered, in order, before the door answers normally again
	chain   map[string][][2]int64 // series → each new batch's register pair, in the order held
	// judge, when set, refuses a batch it names a code for (422), after the signature: the door's interval judgments.
	judge func(b batch.Batch) string
	// digests is every signed document's digest the door verified, hex, in order.
	digests []string
}

func newFakeDoor(t *testing.T, pub ed25519.PublicKey) *fakeDoor {
	return &fakeDoor{t: t, pub: pub, held: map[string]string{}, refuse: map[string]string{}, chain: map[string][][2]int64{}}
}

func (d *fakeDoor) post(body []byte) answer {
	d.posts++
	if len(d.faults) > 0 {
		a := d.faults[0]
		d.faults = d.faults[1:]
		return a
	}
	b, h, opSig, err := decodeBody(body)
	if err != nil {
		d.t.Errorf("the door's decoder refuses the gateway's body: %v", err)
		return answer{status: 400, errorCode: "MALFORMED_PAYLOAD"}
	}
	if err := batch.Validate(b); err != nil {
		d.t.Errorf("the batch fails the door's arithmetic: %v", err)
		return answer{status: 422, errorCode: "REGISTER_MISMATCH"}
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(opSig, "ed25519:"))
	if err != nil || batch.VerifyBatchSignature(h, d.pub, sig) != nil {
		d.t.Errorf("the operator's signature does not verify over the head")
		return answer{status: 403, errorCode: "BATCH_SIGNATURE_INVALID"}
	}
	if err := batch.CheckHead(h, b, false, "testnet"); err != nil {
		d.t.Errorf("the head is not the one the readings state for testnet: %v", err)
		return answer{status: 422, errorCode: "HEAD_MISMATCH"}
	}
	if dig, err := h.Digest(); err == nil {
		d.digests = append(d.digests, hex.EncodeToString(dig[:]))
	}
	if code, ok := d.refuse[b.PeriodStart.UTC().Format(time.RFC3339)]; ok {
		return answer{status: 422, errorCode: code}
	}
	if d.judge != nil {
		if code := d.judge(b); code != "" {
			return answer{status: 422, errorCode: code}
		}
	}
	// The door's retry identity is the readings without their secret (A4 §5.1): a re-send draws a fresh secret.
	hash, err := batch.RetryHash(b)
	if err != nil {
		d.t.Errorf("the batch has no retry identity: %v", err)
		return answer{status: 400, errorCode: "MALFORMED_PAYLOAD"}
	}
	period := fmt.Sprintf("%s/%s %s..%s", b.DeviceID, b.Direction, b.PeriodStart.UTC().Format("15:04"), b.PeriodEnd.UTC().Format("15:04"))
	d.periods = append(d.periods, period)
	if id, ok := d.held[hash]; ok {
		return answer{status: 200, ingestBatchID: id, batchStatus: "PENDING"}
	}
	key := b.DeviceID + "/" + b.Direction
	d.chain[key] = append(d.chain[key], [2]int64{b.RegisterStartWh, b.RegisterEndWh})
	id := fmt.Sprintf("batch-%d", len(d.held)+1)
	d.held[hash] = id
	return answer{status: 202, ingestBatchID: id, batchStatus: "PENDING"}
}

type rig struct {
	t       *testing.T
	dir     string
	key     string
	pub     ed25519.PublicKey
	seed    []byte
	door    *fakeDoor
	now     time.Time
	slept   []time.Duration
	log     bytes.Buffer
	env     map[string]string
	simConf string
	// scheme is what the registry's GET /v1/public/schemes answers: A4 §4.5's body, the window 30 days by default.
	scheme struct {
		status int
		body   string
		err    error
		gets   int
	}
	// listener is what the door's listener answers to a GET — the device map (A4 §5.6) and the anchor status (§5.2) —
	// by URL; nil answers every status poll PENDING and the map with mapPages.
	listener func(url string) (int, []byte, error)
	// mapPages is the device map the listener serves, page by page; gets counts every GET on the listener.
	mapPages []string
	gets     []string
}

// schemesBody is A4 §4.5's body for one scheme whose rule set states the given late-issuance window, on testnet — the
// network every rig run names.
func schemesBody(windowDays int) string {
	b := schemesBodyNoNetwork(windowDays)
	return b[:len(b)-1] + `,"network":"testnet"}`
}

// schemesBodyNoNetwork is the same body with no `network` member.
func schemesBodyNoNetwork(windowDays int) string {
	return fmt.Sprintf(`{"data":[{"scheme_id":"CARBONI-EG-C1","issuing_body":"EgyptERA","status":"ACTIVE",
 "policy_version":{"version":"2026.07.1","effective_from":"2026-07-01T00:00:00Z","params":{"expiry_months":12,
 "matching_resolution":"hourly","late_issuance_window_days":%d},"params_hash":"sha256:00","hcs_anchor":null},
 "trust_root":{"sv":1,"scheme_id":"CARBONI-EG-C1","network":"testnet","issuer_did":"did:hedera:testnet:z6Mk_0.0.15",
 "topics":{"A":"0.0.11","B":"0.0.12","C":"0.0.13","D":"0.0.14","DID":"0.0.15"},"topic_r_genesis":"0.0.20",
 "era_account":"0.0.30","era_custody":"PLACEHOLDER","mirrors":["https://testnet.mirrornode.hedera.com"]},
 "trust_root_hash":"sha256:00"}],
 "next_cursor":null}`, windowDays) // the trust root's members (A4 §4.5) ride beside what the gateway reads
}

func newRig(t *testing.T) *rig {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
		return nil
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "operator-ed25519")
	if err := os.WriteFile(key, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		t.Fatal(err)
		return nil
	}
	r := &rig{t: t, dir: dir, key: key, pub: pub, seed: priv.Seed(), env: map[string]string{
		standin.GatewaySourceVar: "simulator",
	}}
	r.door = newFakeDoor(t, pub)
	r.scheme.status, r.scheme.body = 200, schemesBody(30)
	r.simConf = writeSimConfig(t, `{"origin":"2026-11-03T06:00:00Z","interval_minutes":15,"meters":[
 {"meter_id":"EG-0005-F01-M01","direction":"EXPORT","profile":"solar","capacity_w":5000000,"register_origin_wh":1000000000},
 {"meter_id":"EG-0007-F01-M01","direction":"IMPORT","profile":"factory","capacity_w":2000000,"register_origin_wh":2000000000}]}`)
	return r
}

func (r *rig) run(extra ...string) (int, error) {
	args := []string{"-operator", "OP-EG-0001", "-state-dir", filepath.Join(r.dir, "state"),
		"-network", "testnet", "-schemes-url", "https://api.registry.test/v1/public/schemes"}
	hasSource, seedless, hasPeriod := false, false, false
	for i, a := range extra {
		if a == "-source" {
			hasSource = true
		}
		if a == "-period" {
			hasPeriod = true
		}
		if a == "-key-custody" && i+1 < len(extra) && (extra[i+1] == "dev" || extra[i+1] == "transit") {
			seedless = true
		}
	}
	if !seedless {
		args = append(args, "-key-file", r.key)
	}
	if !hasSource {
		args = append(args, "-source", "simulator", "-simulator-config", r.simConf, "-key-custody", "operator")
	}
	// The rig runs hourly unless a test names a period: the demonstration's period, under which the door's answers
	// are judged hour by hour.
	if !hasPeriod {
		args = append(args, "-period", "hour")
	}
	args = append(args, extra...)
	return run(args, deps{
		now:    func() time.Time { return r.now },
		sleep:  func(d time.Duration) { r.slept = append(r.slept, d) },
		getenv: func(k string) string { return r.env[k] },
		log:    &r.log,
		post:   r.door.post,
		schemes: func(string) (int, []byte, error) {
			r.scheme.gets++
			return r.scheme.status, []byte(r.scheme.body), r.scheme.err
		},
		get: r.get,
	})
}

// get is the door's listener as the gateway's GETs meet it.
func (r *rig) get(url string) (int, []byte, error) {
	r.gets = append(r.gets, url)
	if r.listener != nil {
		return r.listener(url)
	}
	if strings.Contains(url, deviceMapPath) {
		page := 0
		if i := strings.Index(url, "cursor=p"); i >= 0 {
			if _, err := fmt.Sscanf(url[i+len("cursor=p"):], "%d", &page); err != nil {
				return 400, nil, nil
			}
		}
		if page >= len(r.mapPages) {
			return 400, []byte(`{"error_code":"MALFORMED_PAYLOAD"}`), nil
		}
		return 200, []byte(r.mapPages[page]), nil
	}
	id := url[strings.LastIndex(url, "/")+1:]
	return 200, []byte(`{"ingest_batch_id":"` + id + `","status":"PENDING"}`), nil
}

func (r *rig) journal() []entry {
	r.t.Helper()
	f, err := os.Open(filepath.Join(r.dir, "state", "journal.jsonl"))
	if err != nil {
		r.t.Fatal(err)
		return nil
	}
	defer func() {
		if err := f.Close(); err != nil {
			r.t.Error(err)
		}
	}()
	var out []entry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			r.t.Fatal(err)
			return nil
		}
		out = append(out, e)
	}
	return out
}

// ONE RUN SENDS EVERY COMPLETE HOUR, AND A RE-SEND IS IDEMPOTENT (A4 §5.1, §5.5): from the origin at 06:00 to a clock
// at 09:20, three hours of two meters are posted, oldest hour first, each signed over the canonical bytes and carried
// in the door's own body; nothing of the unfinished 09:00 hour is sent. With the journal lost, the next run sends
// the same readings under fresh secrets and the door answers each 200 with the original batch — success, never a
// second batch.
func TestTheGatewaySendsEachCompleteHourAndAReSendIsTheSameBatch(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 9, 20, 0, 0, time.UTC)
	code, err := r.run()
	if code != exitOK || err != nil {
		t.Fatalf("the run answered %d %v\n%s", code, err, r.log.String())
		return
	}
	want := []string{
		"EG-0005-F01-M01/EXPORT 06:00..07:00", "EG-0007-F01-M01/IMPORT 06:00..07:00",
		"EG-0005-F01-M01/EXPORT 07:00..08:00", "EG-0007-F01-M01/IMPORT 07:00..08:00",
		"EG-0005-F01-M01/EXPORT 08:00..09:00", "EG-0007-F01-M01/IMPORT 08:00..09:00",
	}
	if strings.Join(r.door.periods, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the door saw\n%s\nwant\n%s", strings.Join(r.door.periods, "\n"), strings.Join(want, "\n"))
	}
	j := r.journal()
	if len(j) != 6 || j[0].Outcome != outcomeHeld || j[0].IngestBatchID == "" || !strings.HasPrefix(j[0].ReadingsHash, "sha256:") {
		t.Fatalf("the journal holds %+v", j)
	}
	// The next run, an hour on, sends only the new hour.
	r.now = r.now.Add(time.Hour)
	r.door.periods = nil
	if code, err := r.run(); code != exitOK || err != nil || len(r.door.periods) != 2 {
		t.Fatalf("the next run answered %d %v and sent %v, want the 09:00 hour only", code, err, r.door.periods)
		return
	}
	// The journal lost: every hour re-sent, every answer 200 and the original id, no new batch.
	if err := os.Remove(filepath.Join(r.dir, "state", "journal.jsonl")); err != nil {
		t.Fatal(err)
		return
	}
	batches := len(r.door.held)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("the re-send answered %d %v", code, err)
		return
	}
	if len(r.door.held) != batches {
		t.Fatalf("the re-send made %d new batch(es)", len(r.door.held)-batches)
	}
	for _, e := range r.journal() {
		if e.Outcome != outcomeDuplicate || e.HTTPStatus != 200 || e.IngestBatchID == "" {
			t.Fatalf("a re-sent hour was journalled %+v, want DUPLICATE with the original id", e)
		}
	}
}

// A MISSED RUN IS BACKFILLED, BACK TO THE LATE-ISSUANCE WINDOW AND NO FURTHER (BR-DEV-04, A4 §5.5): a clock 32 days
// after the origin sends the hours from the window's floor on — none older, which the door would refuse
// READING_PAST_WINDOW — and the hours it sends abut, each register starting where the previous ended.
func TestAMissedHourIsBackfilledInsideTheWindowOnly(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 12, 5, 6, 30, 0, 0, time.UTC) // 32 days and 30 minutes after the origin
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("the run answered %d %v", code, err)
		return
	}
	j := r.journal()
	floor := r.now.Add(-30 * 24 * time.Hour)
	first, err := time.Parse(time.RFC3339, j[0].PeriodStart)
	if err != nil {
		t.Fatal(err)
		return
	}
	if first.Before(floor) || first.Sub(floor) > time.Hour+windowMargin {
		t.Fatalf("the oldest hour sent is %s; the window's floor is %s", first.Format(time.RFC3339), floor.Format(time.RFC3339))
	}
	last, err := time.Parse(time.RFC3339, j[len(j)-1].PeriodEnd)
	if err != nil {
		t.Fatal(err)
		return
	}
	if !last.Equal(r.now.Truncate(time.Hour)) {
		t.Fatalf("the newest hour sent ends %s, want %s", last.Format(time.RFC3339), r.now.Truncate(time.Hour).Format(time.RFC3339))
	}
	if n := len(j); n != 2*int(last.Sub(first)/time.Hour) {
		t.Fatalf("%d batches for %s..%s — an hour is missing or sent twice", n, first.Format(time.RFC3339), last.Format(time.RFC3339))
	}
	// The backfilled hours abut: each meter's register starts where its previous hour ended (ADR-014).
	for key, pairs := range r.door.chain {
		for i := 1; i < len(pairs); i++ {
			if pairs[i][0] != pairs[i-1][1] {
				t.Fatalf("%s: batch %d starts at %d, the previous ended at %d", key, i, pairs[i][0], pairs[i-1][1])
			}
		}
	}
}

// A TRANSIENT FAULT IS RETRIED WITH BACKOFF, AND 429'S RETRY-AFTER IS HONOURED (A4 §5.2, §5.5): two 503s and a 429
// before the door answers, and the batch is held after four attempts, the waits one second, two seconds, then the
// Retry-After's seven. A fault that outlasts the attempts stops the run with exit 3 — journalled TRANSIENT, nothing
// past it posted — and the next run sends what was left.
func TestATransientFaultIsRetriedWithBackoffAndLeftForTheNextRun(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC) // one hour, two meters
	r.door.faults = []answer{{status: 503}, {status: 503}, {status: 429, retryAfter: 7 * time.Second}}
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("the run answered %d %v", code, err)
		return
	}
	if got := fmt.Sprint(r.slept); got != "[1s 2s 7s]" {
		t.Fatalf("the waits were %s, want [1s 2s 7s]", got)
	}
	if j := r.journal(); j[0].Attempts != 4 || j[0].Outcome != outcomeHeld {
		t.Fatalf("the first batch journalled %+v, want HELD after 4 attempts", j[0])
	}

	r2 := newRig(t)
	r2.now = time.Date(2026, 11, 3, 8, 10, 0, 0, time.UTC) // two hours
	for i := 0; i < 5; i++ {
		r2.door.faults = append(r2.door.faults, answer{transportErr: errors.New("connection refused")})
	}
	code, err := r2.run()
	if code != exitTransient || err == nil {
		t.Fatalf("an exhausted fault answered %d %v, want exit 3", code, err)
		return
	}
	if r2.door.posts != 5 {
		t.Fatalf("%d posts, want the five attempts and nothing past them", r2.door.posts)
	}
	if j := r2.journal(); len(j) != 1 || j[0].Outcome != outcomeTransient || j[0].Detail == "" {
		t.Fatalf("the journal holds %+v, want one TRANSIENT entry", j)
	}
	if code, err := r2.run(); code != exitOK || err != nil || len(r2.door.held) != 4 {
		t.Fatalf("the next run answered %d %v with %d batch(es) held, want all four", code, err, len(r2.door.held))
	}
}

// A REFUSAL IS RECORDED AND NOT RE-SENT (A4 §5.3, §5.5): the door's judgment on the bytes or the registration does not
// change when the same bytes come again, so the refused period is journalled REFUSED with its code, the run answers
// exit 2 having sent everything else, and the next run does not post it — until the operator asks with -retry-refused.
func TestARefusalIsRecordedAndNotReSentUntilAsked(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 8, 10, 0, 0, time.UTC)
	r.door.refuse["2026-11-03T06:00:00Z"] = "CONSENT_MISSING"
	code, err := r.run()
	if code != exitRefused || err == nil {
		t.Fatalf("the run answered %d %v, want exit 2", code, err)
		return
	}
	refused := 0
	for _, e := range r.journal() {
		if e.Outcome == outcomeRefused {
			refused++
			if e.DoorCode != "CONSENT_MISSING" || e.HTTPStatus != 422 {
				t.Fatalf("the refusal journalled %+v", e)
			}
		}
	}
	if refused != 2 || len(r.door.held) != 2 {
		t.Fatalf("%d refused, %d held — want both meters' 06:00 refused and both 07:00 held", refused, len(r.door.held))
	}
	posts := r.door.posts
	if code, err := r.run(); code != exitOK || err != nil || r.door.posts != posts {
		t.Fatalf("the next run answered %d and posted %d time(s), want nothing re-sent", code, r.door.posts-posts)
	}
	delete(r.door.refuse, "2026-11-03T06:00:00Z")
	if code, err := r.run("-retry-refused"); code != exitOK || err != nil || len(r.door.held) != 4 {
		t.Fatalf("-retry-refused answered %d %v with %d held, want the cured period held", code, err, len(r.door.held))
	}
}

// THE GATEWAY NEVER FILLS A GAP (00 §5.3, A4 §5.5): a file export missing the 10:30 interval sends 10:00–10:30 and
// 10:45–11:00 as two batches, each register read from the file; nothing is sent for 10:30. When the interval arrives in
// a later export, the next run sends it alone — the held intervals are not re-sent around it — and the hour is then
// whole at the door.
func TestTheGatewayNeverFillsAGap(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	export := filepath.Join(r.dir, "export")
	if err := os.MkdirAll(export, 0o700); err != nil {
		t.Fatal(err)
		return
	}
	write := func(name, rows string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(export, name), []byte(fileHeader+"\n"+rows), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.csv", "EG-0005-F01-M01,EXPORT,2026-11-03T10:00:00Z,15,100,5100,\n"+
		"EG-0005-F01-M01,EXPORT,2026-11-03T10:15:00Z,15,110,5210,\n"+
		"EG-0005-F01-M01,EXPORT,2026-11-03T10:45:00Z,15,130,5460,ESTIMATED\n")
	r.now = time.Date(2026, 11, 3, 11, 5, 0, 0, time.UTC)
	args := []string{"-source", "file", "-file", export, "-key-custody", "operator"}
	if code, err := r.run(args...); code != exitOK || err != nil {
		t.Fatalf("the run answered %d %v\n%s", code, err, r.log.String())
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 10:00..10:30,EG-0005-F01-M01/EXPORT 10:45..11:00" {
		t.Fatalf("the door saw %s — want the two runs around the gap and nothing for 10:30", got)
	}
	write("b.csv", "EG-0005-F01-M01,EXPORT,2026-11-03T10:30:00Z,15,120,5330,\n")
	r.door.periods = nil
	if code, err := r.run(args...); code != exitOK || err != nil {
		t.Fatalf("the later run answered %d %v", code, err)
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 10:30..10:45" {
		t.Fatalf("the later run sent %s, want the arrived interval alone", got)
	}
}

// A SOURCE WHOSE REGISTER DOES NOT ADVANCE BY THE ENERGY IS REFUSED AT THE SOURCE: nothing of that hour is sent, the
// run answers exit 2, and no register the meter never read reaches the door.
func TestASourceRegisterThatDoesNotAdvanceIsRefusedBeforeTheDoor(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	f := filepath.Join(r.dir, "export.csv")
	if err := os.WriteFile(f, []byte(fileHeader+"\n"+
		"EG-0005-F01-M01,EXPORT,2026-11-03T10:00:00Z,15,100,5100,\n"+
		"EG-0005-F01-M01,EXPORT,2026-11-03T10:15:00Z,15,110,9999,\n"), 0o600); err != nil {
		t.Fatal(err)
		return
	}
	r.now = time.Date(2026, 11, 3, 11, 5, 0, 0, time.UTC)
	code, err := r.run("-source", "file", "-file", f, "-key-custody", "operator")
	if code != exitRefused || err == nil || r.door.posts != 0 {
		t.Fatalf("answered %d with %d post(s), want exit 2 and nothing posted", code, r.door.posts)
	}
}

// THE FILE FORMAT IS READ EXACTLY (A4 §5.5): its header, its columns, UTC instants, and an interval stated twice with
// different values refuse the source by file and line rather than skipping a row.
func TestTheFileFormatIsReadExactly(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"another header":         "meter,direction,t,minutes,wh,register,flags\n",
		"a local instant":        fileHeader + "\nM,EXPORT,2026-11-03T12:00:00+02:00,15,1,1,\n",
		"a fractional instant":   fileHeader + "\nM,EXPORT,2026-11-03T10:00:00.5Z,15,1,1,\n",
		"an interval of 7":       fileHeader + "\nM,EXPORT,2026-11-03T10:00:00Z,7,1,1,\n",
		"a direction of BOTH":    fileHeader + "\nM,BOTH,2026-11-03T10:00:00Z,15,1,1,\n",
		"a missing column":       fileHeader + "\nM,EXPORT,2026-11-03T10:00:00Z,15,1,\n",
		"two values, one period": fileHeader + "\nM,EXPORT,2026-11-03T10:00:00Z,15,1,1,\nM,EXPORT,2026-11-03T10:00:00Z,15,2,2,\n",
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".csv")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
			return
		}
		if _, err := openFileSource(p); err == nil {
			t.Errorf("%s: read, want a refusal", name)
		}
	}
	p := filepath.Join(dir, "ok.csv")
	if err := os.WriteFile(p, []byte(fileHeader+"\nM,EXPORT,2026-11-03T10:00:00Z,15,1,1,TAMPER_EVENT|CLOCK_DRIFT\n"+
		"M,EXPORT,2026-11-03T10:00:00Z,15,1,1,CLOCK_DRIFT|TAMPER_EVENT\n"), 0o600); err != nil {
		t.Fatal(err)
		return
	}
	src, err := openFileSource(p)
	if err != nil {
		t.Fatal(err)
		return
	}
	ivs, err := src.Intervals(Series{"M", "EXPORT"}, time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC), time.Date(2026, 11, 3, 11, 0, 0, 0, time.UTC))
	if err != nil || len(ivs) != 1 || strings.Join(ivs[0].Flags, ",") != "CLOCK_DRIFT,TAMPER_EVENT" {
		t.Fatalf("the same row twice, flags in either order: %+v — want one interval, its flags as a set", ivs)
	}
}

// THE STAND-INS ARE THE DEPLOYMENT'S DECLARATION, AND MAINNET REFUSES THEM (A6 §1.4, decision-log E288, E303): the
// simulator and the development operator signer run only where the environment declares them, a declaration the run
// does not match refuses the start, the retired Carboni-held key is refused by name, and on mainnet neither stand-in
// starts. Each refusal is before any key, journal or door is touched.
func TestTheGatewayGatesItsStandIns(t *testing.T) {
	sim := map[string]string{standin.GatewaySourceVar: "simulator", standin.GatewayKeyVar: "dev"}
	held := map[string]string{standin.GatewayKeyVar: "carboni-held"}
	none := map[string]string{}
	for name, c := range map[string]struct {
		source, custody, network string
		env                      map[string]string
		want                     string
	}{
		"the simulator undeclared":         {"simulator", "operator", "testnet", none, standin.GatewaySourceVar},
		"the dev signer undeclared":        {"file", "dev", "testnet", none, standin.GatewayKeyVar},
		"the simulator declared, file run": {"file", "dev", "testnet", sim, "the declaration and the run"},
		"the dev signer declared, transit": {"simulator", "transit", "testnet", sim, "the declaration and the run"},
		"the retired Carboni-held key":     {"file", "carboni-held", "testnet", held, "retired"},
		"the retired envelope mode":        {"file", "envelope", "testnet", none, "want operator, transit or dev"},
		"the stand-ins on mainnet":         {"simulator", "dev", "mainnet", sim, "refused on mainnet"},
		"no network":                       {"file", "operator", "", none, "-network"},
	} {
		if _, err := gate(c.source, c.custody, c.network, func(k string) string { return c.env[k] }); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v — want a refusal naming %q", name, err, c.want)
		}
	}
	for _, mode := range []string{"operator", "transit"} {
		if _, err := gate("file", mode, "mainnet", func(string) string { return "" }); err != nil {
			t.Errorf("a file source signed under -key-custody %s is refused on mainnet: %v", mode, err)
		}
	}
	if d, err := gate("simulator", "dev", "testnet", func(k string) string { return sim[k] }); err != nil ||
		!d.Simulator || !d.DevKey {
		t.Errorf("the declared stand-ins on testnet: %+v %v", d, err)
	}
	// And the run logs each stand-in at startup.
	r := newRig(t)
	r.env[standin.GatewayKeyVar] = "dev"
	r.env[opsign.DevKeyVar] = hex.EncodeToString(r.seed)
	r.now = time.Date(2026, 11, 3, 6, 10, 0, 0, time.UTC)
	if code, err := r.run("-source", "simulator", "-simulator-config", r.simConf, "-key-custody", "dev",
		"-public-key", multibase.Encode(r.pub)); code != exitOK || err != nil {
		t.Fatalf("answered %d %v", code, err)
		return
	}
	for _, v := range []string{standin.GatewaySourceVar, standin.GatewayKeyVar} {
		if !strings.Contains(r.log.String(), `"level":"WARN","msg":"metering gateway downgraded: `+v) {
			t.Errorf("the startup log does not warn of %s:\n%s", v, r.log.String())
		}
	}
}

// TWO RUNS NEVER INTERLEAVE: the journal is held under an exclusive lock for the run.
func TestTwoRunsNeverShareTheJournal(t *testing.T) {
	dir := t.TempDir()
	j, err := openJournal(dir, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
		return
	}
	defer func() {
		if err := j.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := openJournal(dir, time.Time{}, nil); err == nil || !strings.Contains(err.Error(), "another gateway run") {
		t.Fatalf("a second run opened the held journal: %v", err)
	}
}

// AN ACCOUNT REFUSED ON THE ANCHOR-STATUS READ STOPS THE POLLS FOR THE RUN (A4 §5.2, §5.5): a 401 or 403 there answers
// the operator's account, the same for every batch, so one request is spent, not one per PENDING batch.
func TestAnAccountRefusalStopsTheAnchorPolls(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 9, 20, 0, 0, time.UTC)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("the first run answered %d %v", code, err)
		return
	}
	if len(r.journal()) != 6 {
		t.Fatalf("the first run journalled %d batches, want 6 PENDING", len(r.journal()))
	}
	polls := 0
	r.listener = func(string) (int, []byte, error) {
		polls++
		return 403, []byte(`{"error_code":"FORBIDDEN","message":"the operator's account is suspended"}`), nil
	}
	r.log.Reset()
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("the second run answered %d %v, want 0: a poll refused as not the caller's never changes the exit status", code, err)
		return
	}
	if polls != 1 {
		t.Fatalf("the polls spent %d request(s) against a refused account, want 1", polls)
	}
	if !strings.Contains(r.log.String(), "refuses the operator's account") || !strings.Contains(r.log.String(), `"door_error_code":"FORBIDDEN"`) {
		t.Fatalf("the log does not say the account was refused:\n%s", r.log.String())
	}
}

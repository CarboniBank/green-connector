package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/CarboniBank/green-connector/batch"
)

func journalLine(t *testing.T, e entry) string {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func heldEntry(meter, id string, start time.Time, hours int) entry {
	return entry{At: start.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339), Meter: meter, Direction: "EXPORT",
		PeriodStart: start.Format(time.RFC3339), PeriodEnd: start.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339),
		IntervalMinutes: 60, Readings: hours, Outcome: outcomeHeld, IngestBatchID: id, Status: "PENDING", HTTPStatus: 202}
}

// AN INCOMPLETE LAST LINE IS CUT OFF, AND ANY OTHER UNREADABLE LINE STILL REFUSES THE RUN (A4 §5.5). An append a full
// disk or a crash cut short leaves a last line with no newline that is not an entry: it is an answer that was never
// recorded, so it is dropped with a WARN, the file ends at the last whole entry, and the run goes on. The same
// fragment anywhere else — followed by a newline — is not an entry the gateway wrote, and the run is refused with the
// way out. A last entry that is whole and only lacks its newline is kept and terminated.
func TestAnIncompleteLastLineOfTheJournalIsCutOff(t *testing.T) {
	a, b := heldEntry("M-1", "batch-1", day4, 1), heldEntry("M-1", "batch-2", day4.Add(time.Hour), 1)
	whole := journalLine(t, a) + "\n" + journalLine(t, b) + "\n"
	fragment := journalLine(t, heldEntry("M-1", "batch-3", day4.Add(2*time.Hour), 1))[:57]

	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	if err := os.WriteFile(path, []byte(whole+fragment), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	j, err := openJournal(dir, time.Time{}, slog.New(slog.NewJSONHandler(&log, nil)))
	if err != nil {
		t.Fatalf("a journal whose last append was cut short refuses the run: %v", err)
	}
	if !j.skip(Series{"M-1", "EXPORT"}, day4.Add(time.Hour), false) || j.skip(Series{"M-1", "EXPORT"}, day4.Add(2*time.Hour), false) {
		t.Fatal("the whole entries are not folded in, or the fragment is")
	}
	if !strings.Contains(log.String(), "incomplete append") || !strings.Contains(log.String(), `"line":3`) {
		t.Fatalf("the cut is not logged with its line:\n%s", log.String())
	}
	// The next record lands on a line of its own.
	if err := j.record(heldEntry("M-1", "batch-3", day4.Add(2*time.Hour), 1)); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := whole + journalLine(t, heldEntry("M-1", "batch-3", day4.Add(2*time.Hour), 1)) + "\n"; string(got) != want {
		t.Fatalf("the journal reads\n%s\nwant\n%s", got, want)
	}

	// The fragment in the middle: refused, naming the line and the way out.
	mid := t.TempDir()
	if err := os.WriteFile(filepath.Join(mid, "journal.jsonl"), []byte(journalLine(t, a)+"\n"+fragment+"\n"+journalLine(t, b)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openJournal(mid, time.Time{}, nil); err == nil || !strings.Contains(err.Error(), "journal.jsonl:2") ||
		!strings.Contains(err.Error(), "move the journal aside") {
		t.Fatalf("an unreadable line inside the journal answered %v, want a refusal naming line 2 and the way out", err)
	}
	// A fragment that is the last line but ends in a newline was written whole: refused too.
	nl := t.TempDir()
	if err := os.WriteFile(filepath.Join(nl, "journal.jsonl"), []byte(whole+fragment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openJournal(nl, time.Time{}, nil); err == nil || !strings.Contains(err.Error(), "journal.jsonl:3") {
		t.Fatalf("a terminated unreadable last line answered %v, want a refusal naming line 3", err)
	}

	// A whole last entry with no newline: kept, and terminated so the next append starts its own line.
	bare := t.TempDir()
	barePath := filepath.Join(bare, "journal.jsonl")
	if err := os.WriteFile(barePath, []byte(journalLine(t, a)+"\n"+journalLine(t, b)), 0o600); err != nil {
		t.Fatal(err)
	}
	j2, err := openJournal(bare, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !j2.skip(Series{"M-1", "EXPORT"}, day4.Add(time.Hour), false) {
		t.Fatal("a whole last entry with no newline is not folded in")
	}
	if err := j2.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(barePath); err != nil || string(got) != whole {
		t.Fatalf("the journal reads %q (%v), want the two entries each on its line", got, err)
	}
}

// THE WORKING INDEX HOLDS THE WINDOW, NOT THE FILE (A4 §5.5): an entry that ended before the fold's floor is read and
// not kept — a run asks about no interval that old — while an old batch the journal has not seen ANCHORED is still
// polled, whatever its age, and an entry that straddles the floor is held whole. The file keeps every line.
func TestTheJournalFoldsOnlyTheWindow(t *testing.T) {
	old := heldEntry("M-1", "batch-old", day4.Add(-60*24*time.Hour), 24)
	oldRefused := old
	oldRefused.Outcome, oldRefused.IngestBatchID, oldRefused.Status, oldRefused.DoorCode = outcomeRefused, "", "", "CONSENT_MISSING"
	oldRefused.PeriodStart, oldRefused.PeriodEnd = day4.Add(-59*24*time.Hour).Format(time.RFC3339), day4.Add(-58*24*time.Hour).Format(time.RFC3339)
	straddle := heldEntry("M-1", "batch-straddle", day4.Add(-12*time.Hour), 24)
	recent := heldEntry("M-1", "batch-recent", day4.Add(24*time.Hour), 24)
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	body := journalLine(t, old) + "\n" + journalLine(t, oldRefused) + "\n" + journalLine(t, straddle) + "\n" + journalLine(t, recent) + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := openJournal(dir, day4, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := j.Close(); err != nil {
			t.Error(err)
		}
	}()
	s := Series{"M-1", "EXPORT"}
	if j.skip(s, day4.Add(-60*24*time.Hour), false) || j.skip(s, day4.Add(-59*24*time.Hour), false) {
		t.Error("an entry that ended before the floor is folded in")
	}
	if !j.skip(s, day4.Add(-12*time.Hour), false) || !j.skip(s, day4.Add(11*time.Hour), false) {
		t.Error("an entry that straddles the floor is not held whole")
	}
	if !j.skip(s, day4.Add(30*time.Hour), false) {
		t.Error("an entry inside the window is not folded in")
	}
	if n := len(j.done[s]); n != 48 {
		t.Errorf("the index holds %d intervals, want the 48 of the two entries that end after the floor", n)
	}
	var ids []string
	for _, e := range j.unanchored() {
		ids = append(ids, e.IngestBatchID)
	}
	if strings.Join(ids, ",") != "batch-old,batch-straddle,batch-recent" {
		t.Errorf("the batches to poll are %v, want all three: an old batch not yet seen ANCHORED is polled whatever its age", ids)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != body {
		t.Errorf("opening the journal changed the file (%v)", err)
	}
	// Folded whole with the zero floor: what the fold leaves out is exactly what the floor excludes.
	all := t.TempDir()
	if err := os.WriteFile(filepath.Join(all, "journal.jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ja, err := openJournal(all, time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ja.skip(s, day4.Add(-60*24*time.Hour), false) || !ja.skip(s, day4.Add(-59*24*time.Hour), false) {
		t.Error("with no floor the old entries are not folded in: the probe above proves nothing")
	}
	if err := ja.Close(); err != nil {
		t.Error(err)
	}
}

// THE REFUSED INTERVALS THAT STILL WAIT ARE SAID ON EVERY RUN (A4 §5.5): the run that meets a refusal exits 2; each
// later run skips those intervals and exits 0, and says so — one WARN per series with the door's code and the oldest
// instant, and their count in the pass's line — until -retry-refused cures them.
func TestRefusedIntervalsStillWaitingAreNamedEachRun(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 8, 10, 0, 0, time.UTC)
	r.door.refuse["2026-11-03T06:00:00Z"] = "CONSENT_MISSING"
	if code, err := r.run(); code != exitRefused || err == nil {
		t.Fatalf("the run answered %d %v, want exit 2", code, err)
	}
	standing := func() (warns []map[string]any, count float64) {
		t.Helper()
		count = -1
		for _, line := range strings.Split(strings.TrimSpace(r.log.String()), "\n") {
			var doc map[string]any
			if err := json.Unmarshal([]byte(line), &doc); err != nil {
				t.Fatalf("a log line is not JSON: %s", line)
			}
			msg, ok := doc["msg"].(string)
			if !ok {
				t.Fatalf("a log line carries no msg: %s", line)
			}
			switch {
			case msg == "gateway pass":
				if count, ok = doc["standing_refused"].(float64); !ok {
					t.Fatalf("the summary line carries no standing_refused: %s", line)
				}
			case doc["level"] == "WARN" && strings.Contains(msg, "-retry-refused"):
				warns = append(warns, doc)
			}
		}
		return warns, count
	}
	// The run that met the refusal already counts it.
	if w, n := standing(); len(w) != 2 || n != 8 {
		t.Fatalf("the refusing run named %d series and %v interval(s), want both meters' four intervals\n%s", len(w), n, r.log.String())
	}
	r.log.Reset()
	posts := r.door.posts
	if code, err := r.run(); code != exitOK || err != nil || r.door.posts != posts {
		t.Fatalf("the next run answered %d %v and posted %d time(s), want exit 0 and nothing re-sent", code, err, r.door.posts-posts)
	}
	w, n := standing()
	if len(w) != 2 || n != 8 {
		t.Fatalf("the next run named %d series and %v interval(s), want both meters' four intervals\n%s", len(w), n, r.log.String())
	}
	if w[0]["series"] != "EG-0005-F01-M01/EXPORT" || w[0]["door_error_code"] != "CONSENT_MISSING" ||
		w[0]["oldest"] != "2026-11-03T06:00:00Z" || w[0]["standing_refused"] != float64(4) {
		t.Fatalf("the series' line reads %v", w[0])
	}
	// Cured: nothing waits, and nothing says so.
	delete(r.door.refuse, "2026-11-03T06:00:00Z")
	r.log.Reset()
	if code, err := r.run("-retry-refused"); code != exitOK || err != nil {
		t.Fatalf("-retry-refused answered %d %v", code, err)
	}
	if w, n := standing(); len(w) != 0 || n != 0 {
		t.Fatalf("after the cure %d series and %v interval(s) still wait\n%s", len(w), n, r.log.String())
	}
}

// A BATCH THE REGISTRY NO LONGER HOLDS ENDS THE RUN AS A FAULT, AND IS NEVER SENT AGAIN (A4 §5.5, decision-log E365):
// 404 BATCH_NOT_FOUND on the anchor-status read of a batch the journal holds accepted. The polling and the pass both
// finish — the other batches are polled, the new hour is sent — and the run then exits 1 naming the batch and its
// span; the lost batch's hours are not re-sent, because one that had anchored is restored from the registry's archive
// and a second send would anchor it twice. A 404 that names no such code is not the route's answer and changes nothing.
func TestABatchTheRegistryLostEndsTheRunAsAFault(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("the first run answered %d %v", code, err)
	}
	lostID := r.journal()[0].IngestBatchID
	r.listener = func(url string) (int, []byte, error) {
		id := url[strings.LastIndex(url, "/")+1:]
		if id == lostID {
			return 404, []byte(`{"error_code":"BATCH_NOT_FOUND","message":"no such batch"}`), nil
		}
		return 200, []byte(`{"ingest_batch_id":"` + id + `","status":"ANCHORED","topic_a_seq":7}`), nil
	}
	r.now = r.now.Add(time.Hour)
	r.door.periods = nil
	code, err := r.run()
	if code != exitFault || err == nil || !strings.Contains(err.Error(), lostID) ||
		!strings.Contains(err.Error(), "EG-0005-F01-M01/EXPORT 2026-11-03T06:00:00Z..2026-11-03T07:00:00Z") ||
		!strings.Contains(err.Error(), "Nothing is re-sent") {
		t.Fatalf("the run answered %d %v, want exit 1 naming the lost batch and its span", code, err)
	}
	if len(r.gets) != 2 {
		t.Fatalf("%d poll(s), want both pending batches polled", len(r.gets))
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 07:00..08:00,EG-0007-F01-M01/IMPORT 07:00..08:00" {
		t.Fatalf("the door saw %s, want the new hour only: the pass is finished and the lost hour is not re-sent", got)
	}
	anchored := 0
	for _, e := range r.journal() {
		if e.Outcome == outcomeAnchored {
			anchored++
		}
	}
	if anchored != 1 {
		t.Fatalf("%d batch(es) journalled ANCHORED, want the other one", anchored)
	}
	// It is the fault of every run until the registry holds the batch again.
	if code, err := r.run(); code != exitFault || err == nil {
		t.Fatalf("the next run answered %d %v, want exit 1 again", code, err)
	}
	// A 404 with no BATCH_NOT_FOUND is something between the gateway and the listener: the batch stays PENDING.
	r.listener = func(string) (int, []byte, error) { return 404, []byte(`<html>not found</html>`), nil }
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("a 404 that is not the route's answered %d %v, want exit 0", code, err)
	}
}

// countingSigner counts the signatures asked of it.
type countingSigner struct{ calls int }

func (c *countingSigner) Sign(context.Context, []byte) ([]byte, error) {
	c.calls++
	return make([]byte, 64), nil
}
func (*countingSigner) Mode() string { return "operator" }

// A DRY RUN USES NO KEY (A6 §1.4): it prints the digest it would sign and stops before the signer, so a dry run under
// Transit custody makes no signing call the reconciler cannot match to a batch.
func TestADryRunSignsNothing(t *testing.T) {
	var log bytes.Buffer
	signer := &countingSigner{}
	g := &gateway{signer: signer, operator: "OP-EG-0001", network: "testnet", period: time.Hour, dryRun: true,
		log: slog.New(slog.NewJSONHandler(&log, nil)), now: func() time.Time { return day4.Add(2 * time.Hour) },
		post: func([]byte) answer { t.Error("a dry run posted"); return answer{} }}
	run := []Interval{{Start: day4, Minutes: 60, Wh: 100, RegisterEndWh: 5100, Flags: []string{}}}
	e, err := g.send(Series{"EG-0005-F01-M01", "EXPORT"}, run)
	if err != nil {
		t.Fatal(err)
	}
	if signer.calls != 0 {
		t.Fatalf("a dry run asked the key for %d signature(s), want none", signer.calls)
	}
	if e.Outcome != "" || len(e.HeadDigest) != 64 || !strings.Contains(log.String(), `"head_digest":"`+e.HeadDigest+`"`) {
		t.Fatalf("the dry run's entry is %+v and its log\n%s", e, log.String())
	}
	// The same send for real asks for exactly one: the count above can fail.
	g.dryRun, g.maxAttempts = false, 1
	g.post = func([]byte) answer { return answer{status: 202, ingestBatchID: "batch-1", batchStatus: "PENDING"} }
	j, err := openJournal(t.TempDir(), time.Time{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.j = j
	if _, err := g.send(Series{"EG-0005-F01-M01", "EXPORT"}, run); err != nil || signer.calls != 1 {
		t.Fatalf("a real send asked for %d signature(s) (%v), want one", signer.calls, err)
	}
	if err := j.Close(); err != nil {
		t.Error(err)
	}
}

// A STRAY ARGUMENT REFUSES THE START: the flag package stops at the first argument that is not a flag, so
// `-retry-refused false -dry-run` would drop -dry-run and post for real.
func TestAStrayArgumentRefusesTheStart(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC)
	code, err := r.run("-retry-refused", "false", "-dry-run")
	if code != exitFault || err == nil || !strings.Contains(err.Error(), `unexpected argument "false"`) {
		t.Fatalf("answered %d %v, want exit 1 naming the stray argument", code, err)
	}
	if r.door.posts != 0 || r.scheme.gets != 0 {
		t.Fatalf("%d post(s) and %d scheme read(s) after a stray argument, want none", r.door.posts, r.scheme.gets)
	}
}

// WHAT THE DOOR OR THE HEAD WOULD REFUSE FOR CERTAIN IS REFUSED WHERE IT IS READ (A4 §5.5): an interval off its own
// grid, a flag outside the operator's three or stated twice, and a `meter_id` that is no device code each refuse the
// source by file and line, before anything is signed. A serial is not a device code and is not held to its form.
func TestTheFileRefusesWhatCannotBeSigned(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct{ body, want string }{
		"off the grid":      {fileHeader + "\nM-1,EXPORT,2026-11-03T10:07:00Z,15,1,1,\n", "15-minute grid"},
		"seconds off":       {fileHeader + "\nM-1,EXPORT,2026-11-03T10:00:30Z,60,1,1,\n", "60-minute grid"},
		"an unknown flag":   {fileHeader + "\nM-1,EXPORT,2026-11-03T10:00:00Z,15,1,1,ESTIMATE\n", `"ESTIMATE" is not one of`},
		"a flag twice":      {fileHeader + "\nM-1,EXPORT,2026-11-03T10:00:00Z,15,1,1,ESTIMATED|ESTIMATED\n", "stated twice"},
		"a lower-case code": {fileHeader + "\neg-0005-f01-m01,EXPORT,2026-11-03T10:00:00Z,15,1,1,\n", "is not a device code"},
		"a code with a gap": {fileHeader + "\nEG--0005,EXPORT,2026-11-03T10:00:00Z,15,1,1,\n", "is not a device code"},
	} {
		p := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".csv")
		if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := openFileSource(p)
		if err == nil || !strings.Contains(err.Error(), p+":2: ") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: answered %v, want a refusal at %s:2 saying %q", name, err, p, c.want)
		}
	}
	ok := filepath.Join(dir, "serial.csv")
	if err := os.WriteFile(ok, []byte(fileSerialHeader+"\nsn 12/34_a,EXPORT,2026-11-03T10:45:00Z,15,1,1,CLOCK_DRIFT|ESTIMATED|TAMPER_EVENT\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openFileSource(ok); err != nil {
		t.Errorf("a serial that is no device code, on the grid with the three flags, is refused: %v", err)
	}
	// The gateway's form is the head's: whatever the file admits as a meter_id, the head can be built for, and
	// whatever it refuses, the head refuses too.
	for code, admitted := range map[string]bool{"EG-0005-F01-M01": true, "M1": true, "eg-1": false, "EG--1": false, "-EG": false, "EG-": false, "EG_1": false} {
		if got := deviceCodeForm.MatchString(code); got != admitted {
			t.Errorf("the file admits meter_id %q = %v, want %v", code, got, admitted)
		}
		b := batch.Batch{OperatorID: "OP-EG-0001", DeviceID: code, Direction: "EXPORT", IntervalMinutes: 60,
			PeriodStart: day4, PeriodEnd: day4.Add(time.Hour), RegisterStartWh: 0, RegisterEndWh: 1,
			Readings: []batch.Reading{{T: day4, Wh: 1, Flags: []string{}}}}
		secret, err := batch.NewBatchSecret()
		if err != nil {
			t.Fatal(err)
		}
		b.BatchSecret = secret
		if _, err := batch.BuildHead(b, "READ", "testnet"); (err == nil) != admitted {
			t.Errorf("the head for meter_id %q answers %v, and the file admits it = %v: the two forms differ", code, err, admitted)
		}
	}
}

// A NEGATIVE ENERGY REFUSES ITS HOUR AT THE SOURCE, NOT THE RUN (A4 §5.3, §5.5): it is a register that decreases. The
// hour is named and dropped, the rest of the day goes as the runs around it, the other meter's day is untouched, and
// the run exits 2 — where it once stopped every later series and period with an error naming only an instant.
func TestANegativeEnergyRefusesItsHourNotTheRun(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	rows := hourRows("EG-0005-F01-M01", "EXPORT", day4, 24, 5000)
	// 10:00 states -100 Wh with a register that agrees with it; 11:00 onward continue from that register.
	rows = strings.Replace(rows, "2026-11-04T10:00:00Z,60,100,6100,", "2026-11-04T10:00:00Z,60,-100,5900,", 1)
	for h, reg := 11, int64(5900); h < 24; h++ {
		reg += 100
		old := day4.Add(time.Duration(h)*time.Hour).Format(time.RFC3339) + ",60,100," + strconv.FormatInt(5000+int64(h+1)*100, 10) + ","
		rows = strings.Replace(rows, old, day4.Add(time.Duration(h)*time.Hour).Format(time.RFC3339)+",60,100,"+strconv.FormatInt(reg, 10)+",", 1)
	}
	rows += hourRows("EG-0006-F01-M01", "EXPORT", day4, 24, 9000)
	dir := r.writeExport("a.csv", fileHeader, rows)
	r.now = day4.Add(24*time.Hour + 5*time.Minute)
	code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "1h")
	if code != exitRefused || err == nil {
		t.Fatalf("answered %d %v, want exit 2\n%s", code, err, r.log.String())
	}
	want := "EG-0005-F01-M01/EXPORT 00:00..10:00,EG-0005-F01-M01/EXPORT 11:00..00:00,EG-0006-F01-M01/EXPORT 00:00..00:00"
	if got := strings.Join(r.door.periods, ","); got != want {
		t.Fatalf("the door saw %s, want %s", got, want)
	}
	if !strings.Contains(r.log.String(), `"hour":"2026-11-04T10:00:00Z"`) || !strings.Contains(r.log.String(), "the register decreases") {
		t.Errorf("the refused hour is not named with its reason:\n%s", r.log.String())
	}
}

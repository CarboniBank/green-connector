package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CarboniBank/green-connector/batch"
)

// hourRows is n hourly intervals of one series from `from`, 100 Wh each, the register starting at reg: one CSV row
// apiece, under whichever header the caller writes.
func hourRows(meter, direction string, from time.Time, n int, reg int64) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		reg += 100
		fmt.Fprintf(&b, "%s,%s,%s,60,100,%d,\n", meter, direction, from.Add(time.Duration(i)*time.Hour).Format(time.RFC3339), reg)
	}
	return b.String()
}

// writeExport writes one export file under the rig's export directory.
func (r *rig) writeExport(name, header, rows string) string {
	r.t.Helper()
	dir := filepath.Join(r.dir, "export")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(header+"\n"+rows), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return dir
}

var day4 = time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)

// THE PERIOD IS ALIGNED TO UTC AND TILES THE DAY (A4 §5.5, decision-log E349): from the simulator's origin at 06:00 on
// 3 November to a clock just past midnight on the 5th, a daily gateway sends the 3rd from 06:00 (a partial first
// period) and the 4th whole — one batch per meter and day, two Topic A messages a meter, not forty-two; a 12-hour
// gateway sends the 3rd's 06:00–12:00 and 12:00–24:00 and the 4th's two halves; and a period is never sent before its
// end plus 30 s.
func TestThePeriodIsAlignedToUTCAndTilesTheDay(t *testing.T) {
	for _, c := range []struct {
		period string
		want   []string
	}{
		{"day", []string{
			"EG-0005-F01-M01/EXPORT 06:00..00:00", "EG-0007-F01-M01/IMPORT 06:00..00:00",
			"EG-0005-F01-M01/EXPORT 00:00..00:00", "EG-0007-F01-M01/IMPORT 00:00..00:00"}},
		{"12h", []string{
			"EG-0005-F01-M01/EXPORT 06:00..12:00", "EG-0007-F01-M01/IMPORT 06:00..12:00",
			"EG-0005-F01-M01/EXPORT 12:00..00:00", "EG-0007-F01-M01/IMPORT 12:00..00:00",
			"EG-0005-F01-M01/EXPORT 00:00..12:00", "EG-0007-F01-M01/IMPORT 00:00..12:00",
			"EG-0005-F01-M01/EXPORT 12:00..00:00", "EG-0007-F01-M01/IMPORT 12:00..00:00"}},
	} {
		r := newRig(t)
		r.now = time.Date(2026, 11, 5, 0, 0, 31, 0, time.UTC)
		if code, err := r.run("-period", c.period, "-settle", "0s"); code != exitOK || err != nil {
			t.Fatalf("%s: answered %d %v\n%s", c.period, code, err, r.log.String())
			return
		}
		if got := strings.Join(r.door.periods, "\n"); got != strings.Join(c.want, "\n") {
			t.Fatalf("%s: the door saw\n%s\nwant\n%s", c.period, got, strings.Join(c.want, "\n"))
		}
		for _, e := range r.journal() {
			if e.Period != c.period {
				t.Fatalf("%s: an entry journals period %q", c.period, e.Period)
			}
		}
	}
	// 29 seconds after midnight the 4th is not yet sent: its end plus 30 s has not passed.
	r := newRig(t)
	r.now = time.Date(2026, 11, 5, 0, 0, 29, 0, time.UTC)
	if code, err := r.run("-period", "day", "-settle", "0s"); code != exitOK || err != nil {
		t.Fatalf("answered %d %v", code, err)
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 06:00..00:00,EG-0007-F01-M01/IMPORT 06:00..00:00" {
		t.Fatalf("29 s after midnight the door saw %s, want the 3rd only", got)
	}
}

// THE START REFUSES A PERIOD OR A SETTLE TIME OUTSIDE E349's RULES: a period other than the three; a 12h or daily
// gateway with no -settle; a negative settle; a settle at or above the window less one day; a period longer than it.
// Each refusal posts nothing and journals nothing.
func TestTheStartRefusesAPeriodOrSettleOutsideTheRules(t *testing.T) {
	for name, c := range map[string]struct {
		args   []string
		window int
		want   string
	}{
		"a two-hour period":         {[]string{"-period", "2h"}, 30, "want hour, 12h or day"},
		"a day without settle":      {[]string{"-period", "day"}, 30, "-settle is required"},
		"12h without settle":        {[]string{"-period", "12h"}, 30, "-settle is required"},
		"a negative settle":         {[]string{"-period", "hour", "-settle", "-1s"}, 30, "zero or more"},
		"settle at window less one": {[]string{"-period", "day", "-settle", "696h"}, 30, "at or above"},
		"a day in a 1-day window":   {[]string{"-period", "day", "-settle", "0s"}, 1, "longer than"},
		"a day in a 2-day window":   {[]string{"-period", "day", "-settle", "1h"}, 2, ""},
	} {
		r := newRig(t)
		r.now = time.Date(2026, 11, 3, 8, 10, 0, 0, time.UTC)
		r.scheme.body = schemesBody(c.window)
		code, err := r.run(c.args...)
		if c.want == "" {
			if code != exitOK || err != nil {
				t.Errorf("%s: answered %d %v, want a run", name, code, err)
			}
			continue
		}
		if code != exitFault || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: answered %d %v, want exit 1 naming %q", name, code, err, c.want)
		}
		if r.door.posts != 0 {
			t.Errorf("%s: %d post(s)", name, r.door.posts)
		}
	}
	// The hour's settle defaults to zero; 695 hours, under the bound, is admitted.
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 8, 10, 0, 0, time.UTC)
	if code, err := r.run("-period", "day", "-settle", "695h"); code != exitOK || err != nil {
		t.Errorf("a settle under the bound: %d %v", code, err)
	}
}

// A PERIOD IS SENT ONCE IT HAS SETTLED (A4 §5.5): a daily gateway whose source lacks the day's last two hours at its
// first run after midnight sends nothing for that day — no partial day, no second Topic A message later — and once the
// hours arrive it sends the day as ONE batch. Where they never arrive, the end plus -settle sends the runs the source
// holds.
func TestAPeriodIsSentOnceItHasSettled(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", day4, 22, 5000))
	args := []string{"-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "6h"}
	r.now = day4.Add(24*time.Hour + 5*time.Minute)
	if code, err := r.run(args...); code != exitOK || err != nil || r.door.posts != 0 {
		t.Fatalf("before the export landed: %d %v and %d post(s), want nothing sent", code, err, r.door.posts)
		return
	}
	if !strings.Contains(r.log.String(), "the period has not settled") {
		t.Errorf("the run does not say why it held the day back:\n%s", r.log.String())
	}
	r.writeExport("b.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", day4.Add(22*time.Hour), 2, 5000+2200))
	r.now = r.now.Add(time.Hour)
	if code, err := r.run(args...); code != exitOK || err != nil {
		t.Fatalf("once the export landed: %d %v", code, err)
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 00:00..00:00" || r.door.posts != 1 {
		t.Fatalf("the door saw %s in %d post(s), want the day as one batch", got, r.door.posts)
	}

	// The two hours never arrive: at the end plus six hours the 22 held hours go, as one run.
	r2 := newRig(t)
	r2.env = map[string]string{}
	dir = r2.writeExport("a.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", day4, 22, 5000))
	args = []string{"-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "6h"}
	r2.now = day4.Add(30*time.Hour - time.Second)
	if code, err := r2.run(args...); code != exitOK || err != nil || r2.door.posts != 0 {
		t.Fatalf("a second before settle: %d %v, %d post(s)\n%s", code, err, r2.door.posts, r2.log.String())
		return
	}
	r2.now = day4.Add(30 * time.Hour)
	if code, err := r2.run(args...); code != exitOK || err != nil {
		t.Fatalf("at settle: %d %v", code, err)
		return
	}
	if got := strings.Join(r2.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 00:00..22:00" {
		t.Fatalf("at settle the door saw %s, want the held runs", got)
	}
}

// A CHANGE OF PERIOD ON A LIVE DEPLOYMENT IS SAFE (A4 §5.5): the journal records every interval it sent, so a gateway
// that ran hourly to 08:00 and is restarted daily sends the rest of the day as one partial batch, never an interval
// twice — and the journal's held hours count towards the day's completeness, so it does not wait for settle.
func TestAChangeOfPeriodSkipsTheHeldIntervals(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 8, 5, 0, 0, time.UTC)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("hourly: %d %v", code, err)
		return
	}
	r.door.periods = nil
	r.now = time.Date(2026, 11, 4, 0, 5, 0, 0, time.UTC)
	if code, err := r.run("-period", "day", "-settle", "6h"); code != exitOK || err != nil {
		t.Fatalf("daily: %d %v", code, err)
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 08:00..00:00,EG-0007-F01-M01/IMPORT 08:00..00:00" {
		t.Fatalf("after the change the door saw %s, want the rest of the day as one batch per meter", got)
	}
}

// THE HOURLY SPLIT (A4 §5.5, decision-log E349, E366): a day refused on each of the six codes that judge one interval
// is sent again hour by hour, once, in the same run — 24 new submissions, each journalled — while the parent's entry is
// marked split and holds no interval refused. A refusal that judges the registration or the signature is not split.
// The six are A4 §5.5's list, stated here and not read from the code under test.
func TestADayRefusedOnAnIntervalCodeIsSplitHourByHour(t *testing.T) {
	longer := func(code string) func(batch.Batch) string {
		return func(b batch.Batch) string {
			if b.PeriodEnd.Sub(b.PeriodStart) > time.Hour {
				return code
			}
			return ""
		}
	}
	six := []string{"DEVICE_NOT_ACCREDITED", "READING_CONFLICT", "READING_ALREADY_SUBMITTED", "READING_ALREADY_FINALIZED",
		"READING_PAST_WINDOW", "READING_BEFORE_COMMISSIONING"}
	if len(splitCodes) != len(six) {
		t.Errorf("the gateway splits on %d codes, want A4 §5.5's six: %v", len(splitCodes), splitCodes)
	}
	for _, code := range six {
		r := newRig(t)
		r.env = map[string]string{}
		dir := r.writeExport("a.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", day4, 24, 5000))
		r.door.judge = longer(code)
		r.now = day4.Add(24*time.Hour + 5*time.Minute)
		got, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "1h")
		if got != exitOK || err != nil {
			t.Errorf("%s: answered %d %v, want every hour held", code, got, err)
			continue
		}
		j := r.journal()
		if r.door.posts != 25 || len(j) != 25 || !j[0].Split || j[0].DoorCode != code {
			t.Errorf("%s: %d post(s), journal %d entries, first %+v — want the day refused split, then 24 hours", code,
				r.door.posts, len(j), j[0])
			continue
		}
		for _, e := range j[1:] {
			if e.Outcome != outcomeHeld || e.Readings != 1 {
				t.Errorf("%s: an hour journalled %+v", code, e)
			}
		}
	}
	for _, code := range []string{"CONSENT_MISSING", "BATCH_SIGNATURE_INVALID", "OPERATOR_NOT_MEASUREMENT_BODY"} {
		r := newRig(t)
		r.env = map[string]string{}
		dir := r.writeExport("a.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", day4, 24, 5000))
		r.door.judge = longer(code)
		r.now = day4.Add(24*time.Hour + 5*time.Minute)
		got, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "1h")
		if got != exitRefused || err == nil || r.door.posts != 1 {
			t.Errorf("%s: answered %d with %d post(s), want exit 2 and the day refused once", code, got, r.door.posts)
		}
		if j := r.journal(); len(j) != 1 || j[0].Split {
			t.Errorf("%s: the journal holds %+v, want one unsplit refusal", code, j)
		}
	}
}

// THE SPLIT'S CONCRETE CASE (A4 §5.5): a device whose accreditation takes effect at 14:00 has its first day refused
// DEVICE_NOT_ACCREDITED; the split holds the ten accredited hours and refuses the fourteen before, exit 2. The next run
// sends nothing; once the cause is cured, -retry-refused sends the refused hours — as one run — and nothing else.
func TestTheSplitKeepsTheGoodHoursOfADay(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", day4, 24, 5000))
	accredited := day4.Add(14 * time.Hour)
	r.door.judge = func(b batch.Batch) string {
		if b.PeriodStart.Before(accredited) {
			return "DEVICE_NOT_ACCREDITED"
		}
		return ""
	}
	args := []string{"-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "1h"}
	r.now = day4.Add(24*time.Hour + 5*time.Minute)
	code, err := r.run(args...)
	if code != exitRefused || err == nil {
		t.Fatalf("answered %d %v, want exit 2", code, err)
		return
	}
	var held, refused, split int
	for _, e := range r.journal() {
		switch {
		case e.Split:
			split++
		case e.Outcome == outcomeHeld:
			held++
		case e.Outcome == outcomeRefused:
			refused++
		}
	}
	if split != 1 || held != 10 || refused != 14 || len(r.door.held) != 10 {
		t.Fatalf("split %d, held %d, refused %d — want 1, 10, 14", split, held, refused)
	}
	posts := r.door.posts
	if code, err := r.run(args...); code != exitOK || err != nil || r.door.posts != posts {
		t.Fatalf("the next run: %d %v and %d post(s), want nothing re-sent", code, err, r.door.posts-posts)
	}
	r.door.judge = nil
	r.door.periods = nil
	if code, err := r.run(append(args, "-retry-refused")...); code != exitOK || err != nil {
		t.Fatalf("-retry-refused: %d %v", code, err)
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 00:00..14:00" {
		t.Fatalf("-retry-refused sent %s, want the refused hours as one run", got)
	}
}

// AN HOURLY BATCH NEVER SPLITS: the hour is the unit already.
func TestAnHourlyRefusalIsNotSplit(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC)
	r.door.judge = func(batch.Batch) string { return "READING_CONFLICT" }
	if code, err := r.run(); code != exitRefused || err == nil || r.door.posts != 2 {
		t.Fatalf("answered %d %v with %d post(s), want each meter's hour refused once", code, err, r.door.posts)
	}
	for _, e := range r.journal() {
		if e.Split {
			t.Fatalf("an hourly refusal was split: %+v", e)
		}
	}
}

// A REGISTER FAULT AT THE SOURCE REFUSES ITS HOUR, NOT ITS DAY (A4 §5.5): the bad hour is named and dropped, the other
// hours go as the runs around it, and the run exits 2.
func TestASourceFaultRefusesItsHourNotItsDay(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	rows := hourRows("EG-0005-F01-M01", "EXPORT", day4, 24, 5000)
	// 10:00's register jumps: the hour is the source's fault.
	rows = strings.Replace(rows, "2026-11-04T10:00:00Z,60,100,6100,", "2026-11-04T10:00:00Z,60,100,9999,", 1)
	dir := r.writeExport("a.csv", fileHeader, rows)
	r.now = day4.Add(24*time.Hour + 5*time.Minute)
	code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "1h")
	if code != exitRefused || err == nil {
		t.Fatalf("answered %d %v, want exit 2", code, err)
		return
	}
	// 10:00 does not abut 09:00, and 11:00 does not abut 10:00: the first fault drops 10:00, after which 11:00 starts
	// a run of its own.
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 00:00..10:00,EG-0005-F01-M01/EXPORT 11:00..00:00" {
		t.Fatalf("the door saw %s, want the day around the refused hour", got)
	}
	if !strings.Contains(r.log.String(), `"hour":"2026-11-04T10:00:00Z"`) {
		t.Errorf("the refused hour is not named:\n%s", r.log.String())
	}
}

// THE JOURNAL HOLDS THE SIGNED DIGEST (A4 §5.5, A6 §1.4): head_digest is the 32-byte digest the operator's key signed,
// the one the door verified — what the reconciler matches an unmatched Transit signature to.
func TestTheJournalHoldsTheSignedDigest(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("answered %d %v", code, err)
		return
	}
	j := r.journal()
	if len(j) != len(r.door.digests) {
		t.Fatalf("%d entries, %d digests", len(j), len(r.door.digests))
	}
	for i, e := range j {
		if len(e.HeadDigest) != 64 || e.HeadDigest != r.door.digests[i] {
			t.Fatalf("entry %d journals head_digest %q, the door verified %q", i, e.HeadDigest, r.door.digests[i])
		}
	}
}

// EACH RUN READS THE ANCHORING BACK (A4 §5.2, §5.5): a held batch is polled at the start of the next run, journalled
// ANCHORED with its topic_a_seq once the registry says so, and never polled again; a poll the registry does not answer
// leaves the rest PENDING without touching the run's exit; and a dry run polls nothing.
func TestEachRunPollsItsPendingBatches(t *testing.T) {
	r := newRig(t)
	r.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC)
	if code, err := r.run(); code != exitOK || err != nil {
		t.Fatalf("answered %d %v", code, err)
		return
	}
	if len(r.gets) != 0 {
		t.Fatalf("the first run polled %v with nothing journalled", r.gets)
	}
	// The registry is down for the polls: the run still sends, and exits 0.
	r.listener = func(string) (int, []byte, error) { return 503, nil, nil }
	r.now = r.now.Add(time.Hour)
	if code, err := r.run(); code != exitOK || err != nil || len(r.gets) != 1 {
		t.Fatalf("an unanswered poll: %d %v after %d GET(s), want exit 0 after one", code, err, len(r.gets))
		return
	}
	r.gets = nil
	r.listener = func(url string) (int, []byte, error) {
		id := url[strings.LastIndex(url, "/")+1:]
		return 200, []byte(`{"ingest_batch_id":"` + id + `","status":"ANCHORED","topic_a_seq":44087}`), nil
	}
	if code, err := r.run("-dry-run"); code != exitOK || err != nil || len(r.gets) != 0 {
		t.Fatalf("a dry run: %d %v and %d poll(s), want none", code, err, len(r.gets))
		return
	}
	if code, err := r.run(); code != exitOK || err != nil || len(r.gets) != 4 {
		t.Fatalf("the polls: %d %v after %d GET(s), want the four held batches", code, err, len(r.gets))
		return
	}
	anchored := 0
	for _, e := range r.journal() {
		if e.Outcome == outcomeAnchored {
			anchored++
			if e.TopicASeq != 44087 || e.IngestBatchID == "" {
				t.Fatalf("an anchoring journalled %+v", e)
			}
		}
	}
	if anchored != 4 {
		t.Fatalf("%d batches journalled ANCHORED, want 4", anchored)
	}
	r.gets = nil
	if code, err := r.run(); code != exitOK || err != nil || len(r.gets) != 0 {
		t.Fatalf("after the anchoring: %d %v and %d poll(s), want none", code, err, len(r.gets))
	}
	if !strings.HasSuffix(statusURL("https://ingest.test:8443/v1/meter-batches", "9c4f2a61"), "/v1/meter-batches/9c4f2a61") {
		t.Fatalf("the status URL is %s", statusURL("https://ingest.test:8443/v1/meter-batches", "9c4f2a61"))
	}
}

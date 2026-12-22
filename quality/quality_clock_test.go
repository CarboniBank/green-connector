package quality

import (
	"fmt"
	"regexp"
	"testing"
	"time"
)

// BR-DEV-06(b)'s slot clock is chosen by direction (decision-log E49): IMPORT on Africa/Cairo civil
// time, EXPORT on UTC. The dates below are Egypt's 2026 clock changes as the VENDORED zone data
// states them (zoneinfo/), and TestTheVendoredCivilClockStatesEgyptsClockChanges pins that, so an
// update that moves them fails there rather than quietly turning the tests below into tests of an
// ordinary day.

// cairo is the check's own clock — the vendored zone — never time.LoadLocation, which would read
// whatever the host or the toolchain happens to ship.
func cairo(t *testing.T) *time.Location {
	t.Helper()
	return civilClock
}

// local is a wall-clock time in Cairo. Only unambiguous times are built with it; the two passes
// through the fall-back hour are built from UTC instants.
func local(t *testing.T, y int, m time.Month, d, hh, mm int) time.Time {
	t.Helper()
	return time.Date(y, m, d, hh, mm, 0, 0, cairo(t))
}

func reading(at time.Time, wh int64) StoredReading {
	return StoredReading{T: at, IntervalMinutes: 15, Wh: wh, Quality: QualityOK}
}

func judge1(direction string, first time.Time, hist []StoredReading, r StoredReading) string {
	return JudgeQuality(QualityInput{
		Direction: direction, Technology: techFor(direction), CapacityW: capacity(100_000_000), IntervalMinutes: 15, Policy: always(defaults),
		FirstReading: first, History: hist, Readings: []StoredReading{r},
	})[0]
}

// egypt2026 is Egypt's 2026 clock changes: spring-forward on Friday 24 April at 00:00 local (22:00
// UTC the day before), from +2 to +3; fall-back on Thursday 29 October at 24:00 local (21:00 UTC),
// from +3 to +2 (IANA rule Egypt 2023 max: Apr lastFri 0:00, Oct lastThu 24:00).
var egypt2026 = []struct {
	utc     time.Time
	wantOff int
	wantLoc string
}{
	{time.Date(2026, 4, 23, 21, 59, 0, 0, time.UTC), 2, "2026-04-23 23:59"},
	{time.Date(2026, 4, 23, 22, 0, 0, 0, time.UTC), 3, "2026-04-24 01:00"},
	{time.Date(2026, 10, 29, 20, 59, 0, 0, time.UTC), 3, "2026-10-29 23:59"},
	{time.Date(2026, 10, 29, 21, 0, 0, 0, time.UTC), 2, "2026-10-29 23:00"},
}

// egypt2026Problems reports every way loc disagrees with egypt2026, the transitions included.
func egypt2026Problems(loc *time.Location) []string {
	var out []string
	for _, c := range egypt2026 {
		l := c.utc.In(loc)
		if _, off := l.Zone(); off != c.wantOff*3600 || l.Format("2006-01-02 15:04") != c.wantLoc {
			out = append(out, fmt.Sprintf("%s UTC is %s (UTC%+d); want %s (UTC+%d)",
				c.utc.Format(time.RFC3339), l.Format("2006-01-02 15:04"), off/3600, c.wantLoc, c.wantOff))
		}
	}
	for _, w := range []struct{ from, at time.Time }{
		{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 23, 22, 0, 0, 0, time.UTC)},
		{time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 29, 21, 0, 0, 0, time.UTC)},
	} {
		if _, end := w.from.In(loc).ZoneBounds(); !end.Equal(w.at) {
			out = append(out, fmt.Sprintf("next transition after %s is %v; want %s", w.from.Format(time.DateOnly), end, w.at.Format(time.RFC3339)))
		}
	}
	return out
}

// The vendored zone states Egypt's 2026 clock changes. An update that loses or moves them fails here,
// in CI, before a reading is judged on the wrong clock.
func TestTheVendoredCivilClockStatesEgyptsClockChanges(t *testing.T) {
	for _, p := range egypt2026Problems(civilClock) {
		t.Errorf("vendored Africa/Cairo (tz %s): %s", TZRelease(), p)
	}
	// The clock the check uses is the vendored one, under its own name.
	if clk, ok := SlotClock("IMPORT"); !ok || clk != civilClock || clk.String() != "Africa/Cairo" {
		t.Errorf("SlotClock(IMPORT) = %v, %v; want the vendored Africa/Cairo", clk, ok)
	}
	if clk, ok := SlotClock("EXPORT"); !ok || clk != time.UTC {
		t.Errorf("SlotClock(EXPORT) = %v, %v; want UTC", clk, ok)
	}
	if !regexp.MustCompile(`^[0-9]{4}[a-z]$`).MatchString(TZRelease()) {
		t.Errorf("TZRelease() = %q; want an IANA release id such as 2026d", TZRelease())
	}
}

// The pin can fail: a Cairo with no daylight saving — what a stale or truncated update would give —
// disagrees at every summer instant and at both transitions.
func TestTheCivilClockPinRejectsAZoneWithoutEgyptsDST(t *testing.T) {
	if p := egypt2026Problems(time.FixedZone("Africa/Cairo", 2*3600)); len(p) < 4 {
		t.Fatalf("a fixed +2 zone passed the pin with only %d problem(s): %v", len(p), p)
	}
	if _, err := time.LoadLocationFromTZData("Africa/Cairo", []byte("not a TZif file")); err == nil {
		t.Fatal("garbage loaded as zone data")
	}
}

func TestNextCivilTransitionReadsTheVendoredData(t *testing.T) {
	at, before, after, ok := NextCivilTransition(time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC))
	if !ok || !at.Equal(time.Date(2026, 10, 29, 21, 0, 0, 0, time.UTC)) || before != 3*3600 || after != 2*3600 {
		t.Errorf("NextCivilTransition(2026-09-30) = %v, %d, %d, %v; want 2026-10-29T21:00Z, +3 → +2", at, before, after, ok)
	}
}

// shiftProfile is a factory whose shift starts at 08:00 local: the 08:00 slot draws 10,000 Wh and
// the slots either side 1,000, on each of the 7 local days before `day`.
func shiftProfile(t *testing.T, day time.Time) []StoredReading {
	t.Helper()
	var h []StoredReading
	for k := 1; k <= 7; k++ {
		d := day.AddDate(0, 0, -k)
		y, m, dd := d.Date()
		h = append(h,
			reading(local(t, y, m, dd, 7, 0), 1_000),
			reading(local(t, y, m, dd, 8, 0), 10_000),
			reading(local(t, y, m, dd, 9, 0), 1_000))
	}
	return h
}

// The day after a spring-forward: Saturday 25 April 2026, 08:00 local is 05:00 UTC, where on the six
// days before the change 05:00 UTC was 07:00 local. On the civil clock the shift start is compared
// with the shift starts before it and passes; on the UTC clock it is compared with the quiet hour
// before the shift and is flagged — the false positive E49 removes for IMPORT.
func TestAnImportShiftStartTheDayAfterSpringForwardIsJudgedOnCivilTime(t *testing.T) {
	day := local(t, 2026, 4, 25, 8, 0)
	hist := shiftProfile(t, day)
	first := day.AddDate(0, 0, -8) // old enough on either clock, so only the slot differs

	if got := judge1("IMPORT", first, hist, reading(day, 10_000)); got != QualityOK {
		t.Errorf("IMPORT shift start against its own 08:00s: %s, want OK", got)
	}
	if got := judge1("IMPORT", first, hist, reading(day, 15_001)); got != QualityAnomaly {
		t.Errorf("IMPORT 15,001 Wh against a 10,000 Wh civil slot: %s, want ANOMALY — the check must still fire", got)
	}
	// The same reading on the UTC clock — EXPORT's, and IMPORT's before E49 — is flagged.
	if got := judge1("EXPORT", first, hist, reading(day, 10_000)); got != QualityAnomaly {
		t.Errorf("the same reading on the UTC clock: %s, want ANOMALY (its UTC slot is the 07:00 local quiet hour)", got)
	}
}

// The day after a fall-back: Friday 30 October 2026, 08:00 local is 06:00 UTC, where on the seven
// days before it 06:00 UTC was 09:00 local.
func TestAnImportShiftStartTheDayAfterFallBackIsJudgedOnCivilTime(t *testing.T) {
	day := local(t, 2026, 10, 30, 8, 0)
	hist := shiftProfile(t, day)
	first := day.AddDate(0, 0, -8) // old enough on either clock, so only the slot differs

	if got := judge1("IMPORT", first, hist, reading(day, 10_000)); got != QualityOK {
		t.Errorf("IMPORT shift start after fall-back: %s, want OK", got)
	}
	if got := judge1("EXPORT", first, hist, reading(day, 10_000)); got != QualityAnomaly {
		t.Errorf("the same reading on the UTC clock: %s, want ANOMALY", got)
	}
}

// EXPORT is unchanged by E49: PV output follows the sun, so its slot is the UTC instant across a
// clock change — a reading at 10:00 UTC on the day after spring-forward is compared with the 10:00
// UTC readings, never with the readings at the same local time.
func TestExportKeepsTheUTCSlotAcrossAClockChange(t *testing.T) {
	now := time.Date(2026, 4, 25, 10, 0, 0, 0, time.UTC)
	var hist []StoredReading
	for k := 1; k <= 7; k++ {
		d := now.Add(-time.Duration(k) * 24 * time.Hour)
		hist = append(hist, reading(d, 1_000), reading(d.Add(time.Hour), 9_000))
	}
	first := now.Add(-7 * 24 * time.Hour)
	if got := judge1("EXPORT", first, hist, reading(now, 1_500)); got != QualityOK {
		t.Errorf("exactly 1.5x the UTC slot mean: %s, want OK", got)
	}
	if got := judge1("EXPORT", first, hist, reading(now, 1_501)); got != QualityAnomaly {
		t.Errorf("one Wh past 1.5x the UTC slot mean: %s, want ANOMALY — the 11:00 UTC readings must not enter its slot", got)
	}
}

// Fall-back: on Thursday 29 October 2026 the wall clock shows 23:00–23:59 twice. 23:15 local is
// 20:15 UTC (+3) and again 21:15 UTC (+2). Both readings are judged against the 23:15 slot; on the
// UTC clock the second would be compared with 21:15 UTC on the days before, which was 00:15 local.
func TestBothPassesThroughTheFallBackHourAreJudgedAgainstTheirLocalSlot(t *testing.T) {
	loc := cairo(t)
	firstPass := time.Date(2026, 10, 29, 20, 15, 0, 0, time.UTC)
	secondPass := time.Date(2026, 10, 29, 21, 15, 0, 0, time.UTC)
	if a, b := firstPass.In(loc).Format("15:04"), secondPass.In(loc).Format("15:04"); a != "23:15" || b != "23:15" {
		t.Fatalf("the two passes read %s and %s in Cairo; the tzdata no longer puts the fall-back here", a, b)
	}
	var hist []StoredReading
	for k := 1; k <= 7; k++ {
		d := firstPass.Add(-time.Duration(k) * 24 * time.Hour) // 23:15 local, +3, on each earlier day
		hist = append(hist, reading(d, 1_000), reading(d.Add(time.Hour), 100))
	}
	first := firstPass.Add(-8 * 24 * time.Hour)
	judge := func(direction string, a, b int64) []string {
		return JudgeQuality(QualityInput{
			Direction: direction, Technology: techFor(direction), CapacityW: capacity(100_000_000), IntervalMinutes: 15, Policy: always(defaults),
			FirstReading: first, History: hist,
			Readings: []StoredReading{reading(firstPass, a), reading(secondPass, b)},
		})
	}
	if got := judge("IMPORT", 1_400, 1_400); got[0] != QualityOK || got[1] != QualityOK {
		t.Errorf("both passes at 1.4x the 23:15 mean: %v, want [OK OK]", got)
	}
	if got := judge("IMPORT", 1_400, 1_501); got[0] != QualityOK || got[1] != QualityAnomaly {
		t.Errorf("the second pass one Wh past 1.5x the 23:15 mean: %v, want [OK ANOMALY]", got)
	}
	if got := judge("EXPORT", 1_400, 1_400); got[1] != QualityAnomaly {
		t.Errorf("on the UTC clock the second pass meets the 00:15-local history: %v, want it flagged", got)
	}
}

// Both passes count in a later day's baseline: the day after, 23:15 local's slot holds the fall-back day's 1,000 and
// 3,000. At rank 1 the baseline is 3,000 and at rank 2 it is 1,000 only if both are in the slot; counting the first pass
// alone makes rank 1's baseline 1,000, counting the second alone makes rank 2's 3,000 (a rank past the slot's readings is
// its last), and in either case one of the two verdicts below does not hold.
func TestBothPassesThroughTheFallBackHourCountInTheNextDaysBaseline(t *testing.T) {
	hist := []StoredReading{
		reading(time.Date(2026, 10, 29, 20, 15, 0, 0, time.UTC), 1_000),
		reading(time.Date(2026, 10, 29, 21, 15, 0, 0, time.UTC), 3_000),
	}
	next := local(t, 2026, 10, 30, 23, 15)
	first := next.AddDate(0, 0, -30)
	judgeAt := func(rank int64, wh int64) string {
		p := defaults
		p.BaselineRank = rank
		return JudgeQuality(QualityInput{Direction: "IMPORT", Technology: techFor("IMPORT"), CapacityW: capacity(100_000_000),
			IntervalMinutes: 15, Policy: always(p), FirstReading: first, History: hist, Readings: []StoredReading{reading(next, wh)}})[0]
	}
	if got := judgeAt(1, 4_499); got != QualityOK {
		t.Errorf("4,499 Wh against rank 1 of both passes (3,000): %s, want OK", got)
	}
	if got := judgeAt(2, 1_501); got != QualityAnomaly {
		t.Errorf("1,501 Wh against rank 2 of both passes (1,000): %s, want ANOMALY", got)
	}
}

// Spring-forward: on Friday 24 April 2026 the wall clock goes from 23:59 on Thursday to 01:00, so
// 00:15 local that Friday is no instant and holds no reading. The next day's 00:15 baseline is the
// other six days' 00:15s. The instants either side of the gap — 23:15 Thursday (21:15 UTC) and
// 01:15 Friday (22:15 UTC), one of which a naive conversion of the missing time lands on — must not
// stand in for it.
func TestTheSlotASpringForwardSkipsHoldsNoReading(t *testing.T) {
	sat := local(t, 2026, 4, 25, 0, 15) // +3: 21:15 UTC on Friday
	var hist []StoredReading
	for k := 2; k <= 7; k++ {
		y, m, d := sat.AddDate(0, 0, -k).Date()
		hist = append(hist, reading(local(t, y, m, d, 0, 15), 1_000))
	}
	hist = append(hist,
		reading(time.Date(2026, 4, 23, 21, 15, 0, 0, time.UTC), 50_000), // 23:15 Thursday, +2
		reading(time.Date(2026, 4, 23, 22, 15, 0, 0, time.UTC), 50_000)) // 01:15 Friday, +3
	first := sat.AddDate(0, 0, -8)
	if got := judge1("IMPORT", first, hist, reading(sat, 1_500)); got != QualityOK {
		t.Errorf("exactly 1.5x the six-day 00:15 mean: %s, want OK", got)
	}
	if got := judge1("IMPORT", first, hist, reading(sat, 1_501)); got != QualityAnomaly {
		t.Errorf("one Wh past 1.5x the six-day 00:15 mean: %s, want ANOMALY — a neighbour of the skipped slot entered it", got)
	}
}

// The history the check waits for is counted on the same clock: seven local days before 08:00 on
// Saturday 25 April 2026 is 08:00 on the 18th, 167 hours earlier because the week held a 23-hour
// day. A device whose first reading is that one has its seven days on the civil clock.
func TestTheHistoryTheCheckWaitsForIsCountedInLocalDays(t *testing.T) {
	day := local(t, 2026, 4, 25, 8, 0)
	weekAgo := local(t, 2026, 4, 18, 8, 0)
	if gap := day.Sub(weekAgo); gap != 167*time.Hour {
		t.Fatalf("the local week spans %s; the tzdata no longer puts a spring-forward in it", gap)
	}
	hist := []StoredReading{reading(weekAgo, 1_000)}
	if got := judge1("IMPORT", weekAgo, hist, reading(day, 1_501)); got != QualityAnomaly {
		t.Errorf("a device seven local days old was not judged by the change check: %s", got)
	}
}

// A direction with no slot clock cannot be judged, so it is held — unreachable, because the door
// refuses any direction but IMPORT and EXPORT first (A4 §5.3).
func TestAReadingWithNoSlotClockIsHeld(t *testing.T) {
	r := reading(time.Date(2026, 7, 20, 10, 0, 0, 0, time.UTC), 1)
	if got := judge1("SIDEWAYS", time.Time{}, nil, r); got != QualityAnomaly {
		t.Errorf("an unknown direction: %s, want ANOMALY", got)
	}
	r.Quality = QualityRejected
	if got := judge1("SIDEWAYS", time.Time{}, nil, r); got != QualityRejected {
		t.Errorf("a flag-translated REJECTED under an unknown direction: %s, want REJECTED", got)
	}
}

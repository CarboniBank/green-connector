package main

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// THE SUBMISSION PERIOD (A4 §5.5, decision-log E349): one batch per device, direction and period, the period `hour`,
// `12h` or `day`, aligned to UTC. Each divides 24 hours and is a whole number of hours, and every interval length the
// door admits divides 60 minutes (A4 §5.3), so every regular batch spans whole UTC hours and a day's periods tile it.
// A Cairo-day boundary is rejected in E349: Egypt keeps daylight saving time, so a local day is 23 or 25 hours twice a
// year.
var periods = map[string]time.Duration{"hour": time.Hour, "12h": 12 * time.Hour, "day": 24 * time.Hour}

// settleMargin is how long after a period's end the gateway waits before it may send it: a gateway clock that leads
// the registry's by less than this does not trip READING_IN_FUTURE (A4 §5.3, §5.5).
const settleMargin = 30 * time.Second

// parsePeriod reads -period: one of the three, and nothing else.
func parsePeriod(s string) (time.Duration, error) {
	d, ok := periods[s]
	if !ok {
		return 0, fmt.Errorf("-period %q: want hour, 12h or day (A4 §5.5, decision-log E349)", s)
	}
	return d, nil
}

// periodStart is the start of the UTC-aligned period holding t. time.Truncate rounds to multiples of d since the zero
// time, 0001-01-01 00:00 UTC, so a day starts at 00:00 UTC and a 12-hour period at 00:00 or 12:00 UTC.
func periodStart(t time.Time, d time.Duration) time.Time { return t.UTC().Truncate(d) }

// checkSettle holds -settle to E349's rule: required, with no default, for 12h and day; zero by default for hour;
// never negative.
func checkSettle(period time.Duration, settle time.Duration, stated bool) (time.Duration, error) {
	switch {
	case settle < 0:
		return 0, fmt.Errorf("-settle %s: want a duration of zero or more (A4 §5.5)", settle)
	case !stated && period > time.Hour:
		return 0, fmt.Errorf("-settle is required for -period %s: set it from the time the head-end's export lands; "+
			"no default knows it (A4 §5.5, decision-log E349)", periodName(period))
	}
	return settle, nil
}

// checkAgainstWindow is the start's refusal once the scheme's window is read (A4 §5.5): a period longer than the
// window less one day, or a settle time at or above it, could leave a period's oldest interval outside the window
// before the period is sent.
func checkAgainstWindow(period, settle time.Duration, windowDays int) error {
	bound := time.Duration(windowDays-1) * 24 * time.Hour
	if period > bound {
		return fmt.Errorf("-period %s is longer than the scheme's late_issuance_window_days (%d) less one day: its "+
			"oldest interval could leave the window before the period completes (A4 §5.5)", periodName(period), windowDays)
	}
	if settle >= bound {
		return fmt.Errorf("-settle %s is at or above the scheme's late_issuance_window_days (%d) less one day: a "+
			"period could leave the window while it waits to settle (A4 §5.5)", settle, windowDays)
	}
	return nil
}

func periodName(d time.Duration) string {
	for n, v := range periods {
		if v == d {
			return n
		}
	}
	return d.String()
}

// covered reports whether the spans tile [from, to) with no gap: each span is an interval the source holds or one the
// journal already holds, so a period is complete when everything from its first interval to its end is accounted for.
func covered(spans [][2]time.Time, from, to time.Time) bool {
	sort.Slice(spans, func(i, j int) bool { return spans[i][0].Before(spans[j][0]) })
	cur := from
	for _, s := range spans {
		if !s[1].After(cur) {
			continue
		}
		if s[0].After(cur) {
			return false
		}
		cur = s[1]
	}
	return !cur.Before(to)
}

// registerFault is a source whose register does not advance by an interval's energy, at the interval named.
type registerFault struct {
	at  time.Time
	msg string
}

func (e *registerFault) Error() string { return e.msg }

// sourceRuns is runs over a period's intervals, with the source's register faults refused HOUR BY HOUR (A4 §5.5): an
// hour holding a fault is dropped whole and named, and the rest of the period is cut into runs again — so one bad hour
// at the source never holds back a day's good ones. A fault between two hours drops the later hour, whose first
// interval is the one that does not abut.
func sourceRuns(ivs []Interval) (rs [][]Interval, refused []time.Time, reasons []string, err error) {
	cur := append([]Interval(nil), ivs...)
	for {
		rs, err = runs(cur)
		var rf *registerFault
		if !errors.As(err, &rf) {
			return rs, refused, reasons, err
		}
		hour := rf.at.Truncate(time.Hour)
		refused, reasons = append(refused, hour), append(reasons, rf.msg)
		kept := cur[:0]
		for _, iv := range cur {
			if !iv.Start.Truncate(time.Hour).Equal(hour) {
				kept = append(kept, iv)
			}
		}
		cur = kept
	}
}

// byHour cuts one contiguous run into its UTC hours, for the hourly split (A4 §5.5, decision-log E349).
func byHour(run []Interval) [][]Interval {
	var out [][]Interval
	for _, iv := range run {
		if n := len(out); n > 0 && out[n-1][0].Start.Truncate(time.Hour).Equal(iv.Start.Truncate(time.Hour)) {
			out[n-1] = append(out[n-1], iv)
			continue
		}
		out = append(out, []Interval{iv})
	}
	return out
}

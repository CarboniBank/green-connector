package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CarboniBank/green-connector/quality"
)

func writeSimConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "simulator.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const fleetConfig = `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[
 {"meter_id":"EG-0005-F01-M01","direction":"EXPORT","profile":"solar","capacity_w":5000000,"register_origin_wh":1000000000},
 {"meter_id":"EG-0007-F01-M01","direction":"IMPORT","profile":"factory","capacity_w":2000000,"register_origin_wh":2000000000}]}`

// BR-DEV-06 at the engineering defaults (decision-log E296) with the capacity ceiling at NO tolerance — the simulator
// stays under nameplate, not merely under the allowance: 50 % over the 2nd-highest OK reading of 42 days (IMPORT) or 14
// (EXPORT), a 5 % floor, and the night check at 5 ‰.
var rules = quality.QualityParams{CapacityTolerancePct: 0, RollingDeviationPct: 50, RollingBaselineDays: 7, Shape: 2,
	BaselineRank: 2, LookbackImportDays: 42, LookbackExportDays: 14, FloorPct: 5, NightTolerancePermille: 5}

// judgeYears runs BR-DEV-06's own judge, quality.JudgeQuality, over `years` of the simulator's readings for one meter,
// from the simulator's Cairo, and returns every reading it held.
func judgeYears(t *testing.T, src *simSource, k Series, years int, p quality.QualityParams) (held []quality.StoredReading, n int) {
	t.Helper()
	m := src.meters[k]
	from := src.origin
	ivs, err := src.Intervals(k, from, from.AddDate(years, 0, 0))
	if err != nil {
		t.Fatal(err)
		return nil, 0
	}
	rs := make([]quality.StoredReading, len(ivs))
	for i, iv := range ivs {
		rs[i] = quality.StoredReading{T: iv.Start, IntervalMinutes: iv.Minutes, Wh: iv.Wh, Quality: quality.QualityOK}
	}
	capW := m.CapacityW
	verdicts := quality.JudgeQuality(quality.QualityInput{
		// The simulator's EXPORT meters are photovoltaic arrays and its IMPORT meters consumption meters, so each is judged
		// as that technology (BR-DEV-06; decision-log E320).
		Direction: k.Direction, Technology: simTechnology(k.Direction), CapacityW: &capW, IntervalMinutes: src.interval,
		Policy:       func(time.Time) (quality.QualityParams, bool) { return p, true },
		FirstReading: from, Readings: rs, Lat: cairoLatDeg, Lng: cairoLonDeg,
	})
	for i, v := range verdicts {
		if v != quality.QualityOK {
			held = append(held, rs[i])
		}
	}
	return held, len(rs)
}

// THE LIVE SIMULATOR'S ORDINARY HOURS PASS BR-DEV-06 (decision-log E288): over two years of every interval, through
// the judge the door itself runs, no solar or factory reading is held — not by the ceiling at nameplate, not by the
// upward change check — across both of Egypt's clock changes each year, the season's swing and every Friday and
// Saturday.
func TestTheSimulatorsReadingsPassBRDEV06OverTwoYears(t *testing.T) {
	src, err := openSimulator(writeSimConfig(t, fleetConfig))
	if err != nil {
		t.Fatal(err)
		return
	}
	for _, k := range src.Series() {
		held, n := judgeYears(t, src, k, 2, rules)
		if n < 2*365*96 {
			t.Fatalf("%s: judged %d readings, want two years of 15-minute intervals", k, n)
		}
		if len(held) > 0 {
			t.Errorf("%s: %d of %d readings held; the first at %s, %d Wh", k, len(held), n,
				held[0].T.Format(time.RFC3339), held[0].Wh)
		}
	}
}

// THE PROBE CAN FAIL: the same judge, with the floor taken out, holds readings the simulator would make under a window
// that follows the sun — dawn's rise over a near-zero baseline, the change the fixed window exists to avoid — so the
// test above passing is the model's, not a judge that holds nothing.
func TestTheBRDEV06ProbeHoldsASunriseWindow(t *testing.T) {
	src, err := openSimulator(writeSimConfig(t, fleetConfig))
	if err != nil {
		t.Fatal(err)
		return
	}
	k := Series{Meter: "EG-0005-F01-M01", Direction: "EXPORT"}
	m := src.meters[k]
	from := src.origin
	var rs []quality.StoredReading
	for ts := from; ts.Before(from.AddDate(1, 0, 0)); ts = ts.Add(15 * time.Minute) {
		// A window that follows sunrise and sunset: the sine of the elevation alone, wherever it is positive.
		s := solarSine(ts.Add(7*time.Minute + 30*time.Second))
		wh := int64(0)
		if s > 0 {
			wh = int64(float64(m.CapacityW) / 4 * solarPeak * s)
		}
		rs = append(rs, quality.StoredReading{T: ts, IntervalMinutes: 15, Wh: wh, Quality: quality.QualityOK})
	}
	capW := m.CapacityW
	held := 0
	for _, v := range quality.JudgeQuality(quality.QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV", CapacityW: &capW, IntervalMinutes: 15,
		Policy: func(time.Time) (quality.QualityParams, bool) {
			floorless := rules
			floorless.FloorPct, floorless.NightTolerancePermille = 0, 1000 // the change check alone, with no floor
			return floorless, true
		}, FirstReading: from, Readings: rs}) {
		if v != quality.QualityOK {
			held++
		}
	}
	if held == 0 {
		t.Fatal("a window following the sun held nothing: the probe cannot tell the fixed window from it")
	}
	// WITH ITS FLOOR THE SAME WINDOW PASSES (decision-log E296): the floor keeps a dawn slot whose baseline is near zero
	// judgeable, and no reading falls while the sun is below −3°, so the window E288 fixed to avoid dawn holds is no
	// longer needed. The simulator keeps its fixed window; it passes either way.
	for _, v := range quality.JudgeQuality(quality.QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV", CapacityW: &capW, IntervalMinutes: 15,
		Policy:       func(time.Time) (quality.QualityParams, bool) { return rules, true },
		FirstReading: from, Readings: rs, Lat: cairoLatDeg, Lng: cairoLonDeg}) {
		if v != quality.QualityOK {
			t.Fatal("a window following the sun was held: the floor does not keep dawn judgeable")
		}
	}
}

// ZERO AT NIGHT, A DAYLIGHT CURVE BY DATE, A WORKING WEEK (decision-log E288): no solar energy outside 05:30–14:30
// UTC, a positive reading at every interval inside it on every day, noon higher in June than in December; the factory
// lower on a Friday and a Saturday than on a Sunday at the same civil time, its night base the same every day.
func TestTheSimulatorsProfilesFollowTheSunAndTheWorkingWeek(t *testing.T) {
	src, err := openSimulator(writeSimConfig(t, fleetConfig))
	if err != nil {
		t.Fatal(err)
		return
	}
	solar := src.meters[Series{"EG-0005-F01-M01", "EXPORT"}]
	for d := src.origin; d.Before(src.origin.AddDate(5, 0, 0)); d = d.AddDate(0, 0, 1) {
		for ts := d; ts.Before(d.Add(24 * time.Hour)); ts = ts.Add(15 * time.Minute) {
			mins := ts.Hour()*60 + ts.Minute()
			wh := src.wh(solar, ts)
			inside := mins >= solarWindowStart && mins < solarWindowEnd
			if !inside && wh != 0 {
				t.Fatalf("%s: %d Wh outside the window", ts.Format(time.RFC3339), wh)
			}
			if inside {
				// The sun is up at both ends of every interval in the window, on every day of five years.
				if solarSine(ts) < 0.05 || solarSine(ts.Add(15*time.Minute)) < 0.05 {
					t.Fatalf("%s: the sun is at or near the horizon inside the window", ts.Format(time.RFC3339))
				}
				if wh < 1000 {
					t.Fatalf("%s: %d Wh inside the window — too small to stay clear of whole-Wh rounding", ts.Format(time.RFC3339), wh)
				}
			}
		}
	}
	noon := func(y int, mo time.Month, d int) int64 {
		return src.wh(solar, time.Date(y, mo, d, 9, 45, 0, 0, time.UTC))
	}
	if noon(2027, 6, 21) <= noon(2026, 12, 21) {
		t.Errorf("noon in June (%d Wh) is not above noon in December (%d Wh)", noon(2027, 6, 21), noon(2026, 12, 21))
	}

	factory := src.meters[Series{"EG-0007-F01-M01", "IMPORT"}]
	cairo, _ := quality.SlotClock("IMPORT")
	at := func(d int, h int) int64 { return src.wh(factory, time.Date(2026, 11, d, h, 0, 0, 0, cairo)) }
	// 2026-11-06 is a Friday, 11-07 a Saturday, 11-08 a Sunday.
	if at(6, 11) >= at(8, 11) || at(7, 11) >= at(8, 11) {
		t.Errorf("11:00 civil: Friday %d, Saturday %d, Sunday %d Wh — the weekend is not lower", at(6, 11), at(7, 11), at(8, 11))
	}
	if r := float64(at(6, 3)) / float64(at(8, 3)); r < 0.9 || r > 1.1 {
		t.Errorf("03:00 civil: Friday's base is %.2f of Sunday's, want the same base", r)
	}
	if at(8, 3) >= at(8, 11) {
		t.Errorf("a working day draws %d Wh at 03:00 and %d at 11:00 — no working-day profile", at(8, 3), at(8, 11))
	}
}

// THE SIMULATOR IS A FUNCTION OF THE INTERVAL (decision-log E288): two sources over one configuration give the same
// readings and the same register whatever order the hours are asked in, so a re-send carries the same readings
// and a backfilled hour fits between its neighbours; consecutive hours abut, and each hour's register advances by its
// energy.
func TestTheSimulatorIsDeterministicAndItsRegisterContinuous(t *testing.T) {
	cfg := writeSimConfig(t, fleetConfig)
	a, err := openSimulator(cfg)
	if err != nil {
		t.Fatal(err)
		return
	}
	b, err := openSimulator(cfg)
	if err != nil {
		t.Fatal(err)
		return
	}
	k := Series{"EG-0005-F01-M01", "EXPORT"}
	h0 := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	var prevEnd int64 = -1
	for i := 0; i < 6; i++ {
		h := h0.Add(time.Duration(i) * time.Hour)
		ivs, err := a.Intervals(k, h, h.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
			return
		}
		rs, err := runs(ivs)
		if err != nil || len(rs) != 1 || len(rs[0]) != 4 {
			t.Fatalf("%s: %d run(s), %v — want one run of four", h.Format(time.RFC3339), len(rs), err)
			return
		}
		start := ivs[0].RegisterEndWh - ivs[0].Wh
		if prevEnd >= 0 && start != prevEnd {
			t.Fatalf("%s starts at %d, the previous hour ended at %d", h.Format(time.RFC3339), start, prevEnd)
		}
		prevEnd = ivs[3].RegisterEndWh
	}
	// Asked backwards, from a fresh source: the same intervals.
	for i := 5; i >= 0; i-- {
		h := h0.Add(time.Duration(i) * time.Hour)
		x, errA := a.Intervals(k, h, h.Add(time.Hour))
		y, errB := b.Intervals(k, h, h.Add(time.Hour))
		if errA != nil || errB != nil || len(x) != len(y) {
			t.Fatalf("%s: %v %v, %d and %d intervals", h.Format(time.RFC3339), errA, errB, len(x), len(y))
			return
		}
		for j := range x {
			if x[j].Wh != y[j].Wh || x[j].RegisterEndWh != y[j].RegisterEndWh {
				t.Fatalf("%s: two sources disagree at %d: %+v vs %+v", h.Format(time.RFC3339), j, x[j], y[j])
			}
		}
	}
	// Before the origin the simulator holds nothing.
	if ivs, err := a.Intervals(k, a.origin.Add(-time.Hour), a.origin); err != nil || len(ivs) != 0 {
		t.Fatalf("the simulator answered %d interval(s) before its origin", len(ivs))
	}
}

// THE CONFIGURATION NAMES METERS AND NOTHING ELSE, each in the direction its profile is for.
func TestTheSimulatorConfigurationIsRefusedWhereItIsWrong(t *testing.T) {
	for name, body := range map[string]string{
		"an unknown member":         `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[],"x":1}`,
		"an origin off the hour":    `{"origin":"2026-11-01T00:30:00Z","interval_minutes":15,"meters":[{"meter_id":"M","direction":"EXPORT","profile":"solar","capacity_w":1,"register_origin_wh":0}]}`,
		"an interval of 7":          `{"origin":"2026-11-01T00:00:00Z","interval_minutes":7,"meters":[{"meter_id":"M","direction":"EXPORT","profile":"solar","capacity_w":1,"register_origin_wh":0}]}`,
		"solar importing":           `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[{"meter_id":"M","direction":"IMPORT","profile":"solar","capacity_w":1,"register_origin_wh":0}]}`,
		"a battery profile":         `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[{"meter_id":"M","direction":"EXPORT","profile":"battery","capacity_w":1,"register_origin_wh":0}]}`,
		"no meter":                  `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[]}`,
		"a meter named twice":       `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[{"meter_id":"M","direction":"EXPORT","profile":"solar","capacity_w":1,"register_origin_wh":0},{"meter_id":"M","direction":"EXPORT","profile":"solar","capacity_w":1,"register_origin_wh":0}]}`,
		"no capacity":               `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[{"meter_id":"M","direction":"EXPORT","profile":"solar","capacity_w":0,"register_origin_wh":0}]}`,
		"a negative register start": `{"origin":"2026-11-01T00:00:00Z","interval_minutes":15,"meters":[{"meter_id":"M","direction":"EXPORT","profile":"solar","capacity_w":1,"register_origin_wh":-1}]}`,
	} {
		if _, err := openSimulator(writeSimConfig(t, body)); err == nil || !strings.Contains(err.Error(), "simulator-config") {
			t.Errorf("%s: %v — want a refusal", name, err)
		}
	}
}

// A WORKING DAY AFTER A WEEK THAT HELD ONLY ITS WEEKEND STAYS UNDER THE CHANGE CHECK (decision-log E288): a gateway
// that was down Sunday to Thursday leaves the next Sunday's slot baseline holding only Friday and Saturday, the lower
// days; the factory's weekend ratio keeps a working day under BR-DEV-06(b)'s 50 % even then.
func TestAWorkingDayAfterAWeekendOnlyWeekIsNotHeld(t *testing.T) {
	src, err := openSimulator(writeSimConfig(t, fleetConfig))
	if err != nil {
		t.Fatal(err)
		return
	}
	k := Series{"EG-0007-F01-M01", "IMPORT"}
	m := src.meters[k]
	cairo, _ := quality.SlotClock("IMPORT")
	// Two full weeks, then 2026-11-15 (Sunday) to 11-19 (Thursday) missing, then Friday, Saturday and Sunday 11-22.
	gapFrom := time.Date(2026, 11, 15, 0, 0, 0, 0, cairo)
	gapTo := time.Date(2026, 11, 20, 0, 0, 0, 0, cairo)
	ivs, err := src.Intervals(k, src.origin, time.Date(2026, 11, 23, 0, 0, 0, 0, cairo))
	if err != nil {
		t.Fatal(err)
		return
	}
	var rs []quality.StoredReading
	for _, iv := range ivs {
		if !iv.Start.Before(gapFrom) && iv.Start.Before(gapTo) {
			continue
		}
		rs = append(rs, quality.StoredReading{T: iv.Start, IntervalMinutes: 15, Wh: iv.Wh, Quality: quality.QualityOK})
	}
	capW := m.CapacityW
	// The 2nd-highest over 42 days still sees the working days before the gap (decision-log E296).
	for i, v := range quality.JudgeQuality(quality.QualityInput{Direction: "IMPORT", Technology: "NONE", CapacityW: &capW, IntervalMinutes: 15,
		Policy:       func(time.Time) (quality.QualityParams, bool) { return rules, true },
		FirstReading: src.origin, Readings: rs, Lat: cairoLatDeg, Lng: cairoLonDeg}) {
		if v != quality.QualityOK {
			t.Fatalf("%s held (%d Wh) after a week holding only its weekend", rs[i].T.In(cairo).Format(time.RFC3339), rs[i].Wh)
		}
	}
}

// simTechnology is the technology a simulated meter stands for: a photovoltaic array when it exports, a consumption
// meter when it imports.
func simTechnology(direction string) string {
	if direction == "IMPORT" {
		return "NONE"
	}
	return "SOLAR_PV"
}

package quality

import (
	"testing"
	"time"
)

// defaults is a version of the change check's one shape whose baseline is the slot's second-highest OK reading over
// the re-arm window, with no floor: over a constant history that is the history's value, so the slot mechanics below
// read plainly. Its night tolerance is the whole capacity, so the night check never decides a reading they judge.
var defaults = QualityParams{CapacityTolerancePct: 30, RollingDeviationPct: 50, RollingBaselineDays: 7, Shape: 2,
	BaselineRank: 2, LookbackImportDays: 7, LookbackExportDays: 7, FloorPct: 0, NightTolerancePermille: 1000}

// firstShape is a rule set stating only the keys a version cut before the second shape would: the deviation and the
// baseline days, none of schemeparams.Shape2Keys. It is no shape a reader judges (decision-log E296, refined
// 2026-11-21), so every reading it covers is held.
var firstShape = QualityParams{CapacityTolerancePct: 30, RollingDeviationPct: 50, RollingBaselineDays: 7, Shape: 1}

// shape2 is a version of the second shape at the engineering defaults (BR-DEV-06(b) and (c), decision-log E296).
var shape2 = QualityParams{CapacityTolerancePct: 30, RollingDeviationPct: 50, RollingBaselineDays: 7, Shape: 2,
	BaselineRank: 2, LookbackImportDays: 42, LookbackExportDays: 14, FloorPct: 5, NightTolerancePermille: 5}

func always(p QualityParams) func(time.Time) (QualityParams, bool) {
	return func(time.Time) (QualityParams, bool) { return p, true }
}

func capacity(w int64) *int64 { return &w }

// BR-DEV-06(a) at its boundary: a 100 kW device over 15 minutes may deliver 25,000 Wh, and 30 %
// over-panelling takes that to 32,500 Wh. The boundary itself is not over it.
func TestTheCeilingAdmitsOverPanellingAndFlagsWhatIsPhysicallyImpossible(t *testing.T) {
	for _, c := range []struct {
		wh   int64
		want bool
	}{
		{25_000, false}, // nameplate
		{32_500, false}, // exactly nameplate × 1.3
		{32_501, true},  // one Wh over the allowance
		{250_000, true}, // ten times nameplate
		{0, false},
	} {
		if got := OverCeiling(c.wh, 100_000, 15, 30); got != c.want {
			t.Errorf("OverCeiling(%d Wh, 100 kW, 15 min, 30%%) = %v, want %v", c.wh, got, c.want)
		}
	}
	// The interval length enters the ceiling: 60 minutes of the same device may deliver four times as much.
	if OverCeiling(130_000, 100_000, 60, 30) {
		t.Error("130 kWh in an hour from a 100 kW device at 30% tolerance was flagged")
	}
	// A 0 % tolerance is the literal reading E12 rejected; the arithmetic still honours it.
	if !OverCeiling(25_001, 100_000, 15, 0) {
		t.Error("a 0% tolerance did not flag one Wh over nameplate")
	}
}

func TestTheChangeCheckIsUpwardOnly(t *testing.T) {
	// A 7-day mean of 1,000 Wh.
	if OverBaseline(1_500, 7_000, 7, 50) {
		t.Error("exactly 50% over the mean was flagged; the rule is MORE than 50%")
	}
	if !OverBaseline(1_501, 7_000, 7, 50) {
		t.Error("one Wh past 50% over the mean was not flagged")
	}
	if OverBaseline(0, 7_000, 7, 50) || OverBaseline(400, 7_000, 7, 50) {
		t.Error("a reading BELOW its baseline was flagged — the check is upward only")
	}
	if OverBaseline(1_000_000, 0, 0, 50) {
		t.Error("an empty baseline flagged a reading; with no mean there is nothing to exceed")
	}
}

// history builds one OK reading per day at the same UTC instant, `days` days back from t.
func history(t time.Time, days int, wh int64) []StoredReading {
	var out []StoredReading
	for k := 1; k <= days; k++ {
		out = append(out, StoredReading{T: t.Add(-time.Duration(k) * 24 * time.Hour), IntervalMinutes: 15, Wh: wh, Quality: QualityOK})
	}
	return out
}

func TestJudgeQualityAppliesBothChecksToAnOKReadingOnly(t *testing.T) {
	now := time.Date(2026, 7, 20, 10, 15, 0, 0, time.UTC)
	hist := history(now, 7, 1_000)
	first := now.Add(-7 * 24 * time.Hour)
	judge := func(wh int64, flagged string, h []StoredReading, first time.Time) string {
		return JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV",
			CapacityW: capacity(100_000), IntervalMinutes: 15, Policy: always(defaults),
			FirstReading: first, History: h,
			Readings: []StoredReading{{T: now, Wh: wh, Quality: flagged}},
		})[0]
	}
	for _, c := range []struct {
		name  string
		wh    int64
		in    string
		h     []StoredReading
		first time.Time
		want  string
	}{
		{"within both checks", 1_200, QualityOK, hist, first, QualityOK},
		{"an upward spike against the 7-day slot mean", 1_600, QualityOK, hist, first, QualityAnomaly},
		{"a reading far below the mean is never flagged", 10, QualityOK, hist, first, QualityOK},
		{"ten times nameplate", 250_000, QualityOK, hist, first, QualityAnomaly},
		{"a spike with under 7 days of history is not judged by (b)", 5_000, QualityOK,
			history(now, 6, 1_000), now.Add(-6 * 24 * time.Hour), QualityOK},
		{"under 7 days of history does not exempt the ceiling", 250_000, QualityOK,
			history(now, 6, 1_000), now.Add(-6 * 24 * time.Hour), QualityAnomaly},
		{"a flag-translated REJECTED stays REJECTED", 1_600, QualityRejected, hist, first, QualityRejected},
		{"a flag-translated ANOMALY stays ANOMALY", 100, QualityAnomaly, hist, first, QualityAnomaly},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := judge(c.wh, c.in, c.h, c.first); got != c.want {
				t.Errorf("verdict = %s, want %s", got, c.want)
			}
		})
	}
}

// The baseline is the same clock slot on earlier days, never the hour: 10:15's baseline is the
// 10:15s, so a history of large 10:00 readings says nothing about it.
func TestTheBaselineIsTheSlotAndNotTheHour(t *testing.T) {
	now := time.Date(2026, 7, 20, 10, 15, 0, 0, time.UTC)
	var h []StoredReading
	for k := 1; k <= 7; k++ {
		day := now.Add(-time.Duration(k) * 24 * time.Hour)
		h = append(h,
			StoredReading{T: day.Add(-15 * time.Minute), IntervalMinutes: 15, Wh: 9_000, Quality: QualityOK}, // 10:00
			StoredReading{T: day, IntervalMinutes: 15, Wh: 1_000, Quality: QualityOK})                        // 10:15
	}
	got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV",
		CapacityW: capacity(100_000), IntervalMinutes: 15, Policy: always(defaults),
		FirstReading: now.Add(-8 * 24 * time.Hour), History: h,
		Readings: []StoredReading{{T: now, Wh: 2_000, Quality: QualityOK}},
	})[0]
	if got != QualityAnomaly {
		t.Errorf("2,000 Wh against a 10:15 mean of 1,000 = %s; the 10:00 readings must not dilute the slot", got)
	}
}

// Only OK readings form the baseline: an ANOMALY day does not raise the bar a later spike is
// measured against, and a length the reading does not share is not its slot.
func TestTheBaselineCountsOnlyOKReadingsOfTheSameLength(t *testing.T) {
	now := time.Date(2026, 7, 20, 10, 0, 0, 0, time.UTC)
	h := history(now, 7, 1_000)
	h[0].Wh, h[0].Quality = 100_000, QualityAnomaly // yesterday, held
	got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV",
		CapacityW: capacity(1_000_000), IntervalMinutes: 15, Policy: always(defaults),
		FirstReading: now.Add(-7 * 24 * time.Hour), History: h,
		Readings: []StoredReading{{T: now, Wh: 1_600, Quality: QualityOK}},
	})[0]
	if got != QualityAnomaly {
		t.Errorf("an ANOMALY reading entered the baseline: verdict %s", got)
	}

	// A 60-minute device: its history is its own 60-minute intervals.
	var h60 []StoredReading
	for k := 1; k <= 7; k++ {
		h60 = append(h60, StoredReading{T: now.Add(-time.Duration(k) * 24 * time.Hour), IntervalMinutes: 60, Wh: 4_000, Quality: QualityOK})
	}
	judge60 := func(wh int64) string {
		return JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV",
			CapacityW: capacity(1_000_000), IntervalMinutes: 60, Policy: always(defaults),
			FirstReading: now.Add(-7 * 24 * time.Hour), History: h60,
			Readings: []StoredReading{{T: now, Wh: wh, Quality: QualityOK}},
		})[0]
	}
	if judge60(6_000) != QualityOK || judge60(6_001) != QualityAnomaly {
		t.Error("a 60-minute reading is not compared interval for interval with its own 60-minute history")
	}
	// ...and 15-minute history at that instant is not its slot, so it has no baseline at all.
	if got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV",
		CapacityW: capacity(1_000_000), IntervalMinutes: 60, Policy: always(defaults),
		FirstReading: now.Add(-7 * 24 * time.Hour), History: history(now, 7, 10),
		Readings: []StoredReading{{T: now, Wh: 6_001, Quality: QualityOK}},
	})[0]; got != QualityOK {
		t.Errorf("15-minute history judged a 60-minute reading: %s", got)
	}
}

// A submission spanning more than the window judges its later days against its earlier ones AS
// JUDGED: a spike on one day is held and does not enter the next week's baseline as OK.
func TestASubmissionsOwnEarlierDaysFormItsLaterBaselineAsJudged(t *testing.T) {
	start := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	var rs []StoredReading
	for d := 0; d < 9; d++ {
		wh := int64(1_000)
		if d == 7 {
			wh = 5_000 // day eight: a spike against days one to seven
		}
		rs = append(rs, StoredReading{T: start.Add(time.Duration(d) * 24 * time.Hour), IntervalMinutes: 15, Wh: wh, Quality: QualityOK})
	}
	got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV",
		CapacityW: capacity(1_000_000), IntervalMinutes: 15, Policy: always(defaults),
		FirstReading: start, History: rs, Readings: rs,
	})
	for d, v := range got {
		want := QualityOK
		if d == 7 {
			want = QualityAnomaly
		}
		if v != want {
			t.Errorf("day %d: %s, want %s", d+1, v, want)
		}
	}
}

// The parameters are the covering version's, read per production hour.
func TestTheParametersAreThePolicyVersionsForTheHour(t *testing.T) {
	cut := time.Date(2026, 7, 20, 11, 0, 0, 0, time.UTC)
	policy := func(h time.Time) (QualityParams, bool) {
		if h.Before(cut) {
			return defaults, true
		}
		successor := defaults
		successor.CapacityTolerancePct = 0
		return successor, true
	}
	in := QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV",
		CapacityW: capacity(100_000), IntervalMinutes: 15, Policy: policy,
		Readings: []StoredReading{
			{T: cut.Add(-15 * time.Minute), Wh: 30_000, Quality: QualityOK}, // 10:45, 30 % allowance
			{T: cut, Wh: 30_000, Quality: QualityOK},                        // 11:00, 0 % allowance
		},
	}
	got := JudgeQuality(in)
	if got[0] != QualityOK || got[1] != QualityAnomaly {
		t.Errorf("verdicts %v; the 10:45 reading is judged by the version covering 10:00, the 11:00 one by its successor", got)
	}
}

func TestAReadingThatCannotBeJudgedIsHeld(t *testing.T) {
	r := []StoredReading{{T: time.Date(2026, 7, 20, 10, 0, 0, 0, time.UTC), Wh: 1, Quality: QualityOK}}
	none := func(time.Time) (QualityParams, bool) { return QualityParams{}, false }
	if got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV", CapacityW: capacity(100_000), IntervalMinutes: 15, Policy: none, Readings: r})[0]; got != QualityAnomaly {
		t.Errorf("no covering policy version: %s, want ANOMALY", got)
	}
	if got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV", CapacityW: nil, IntervalMinutes: 15, Policy: always(defaults), Readings: r})[0]; got != QualityAnomaly {
		t.Errorf("no capacity: %s, want ANOMALY", got)
	}
}

// ---- the second shape (BR-DEV-06(b) and (c); decision-log E296) -----------------------------------------------------
//
// One device throughout: 100 kW over 15 minutes, so a full interval is 25 000 Wh, the floor (5 %) 1 250 Wh and the
// night tolerance (5 ‰) 125 Wh.

const benbanLat, benbanLng = 24.4553, 32.7397

// judge2 judges one OK reading at `at` against `hist`, under shape 2, for a device first read `firstDays` days before.
func judge2(at time.Time, direction string, wh int64, hist []StoredReading, firstDays int, exempt bool) string {
	return JudgeQuality(QualityInput{Direction: direction, Technology: techFor(direction), CapacityW: capacity(100_000), IntervalMinutes: 15,
		Policy: always(shape2), FirstReading: at.Add(-time.Duration(firstDays) * 24 * time.Hour), History: hist,
		Lat: benbanLat, Lng: benbanLng, NightExempt: func(time.Time, int) bool { return exempt },
		Readings: []StoredReading{{T: at, Wh: wh, Quality: QualityOK}}})[0]
}

// day returns one reading `k` days before `at` at the same instant.
func day(at time.Time, k int, wh int64, q string) StoredReading {
	return StoredReading{T: at.Add(-time.Duration(k) * 24 * time.Hour), IntervalMinutes: 15, Wh: wh, Quality: q}
}

// THE BASELINE IS THE RANK-TH HIGHEST OK READING, so one inflated reading that passed does not become the baseline:
// against thirteen days of 10 000 Wh and one of 20 000 Wh the 2nd-highest is 10 000, and 16 000 is 60 % over it and
// 6 000 Wh past the floor. A plain maximum (rank 1) would have taken the 20 000 and passed it.
func TestTheSecondShapesBaselineIsTheRankthHighestOKReading(t *testing.T) {
	at := time.Date(2026, 7, 20, 10, 15, 0, 0, time.UTC)
	var hist []StoredReading
	for k := 1; k <= 14; k++ {
		wh := int64(10_000)
		if k == 3 {
			wh = 20_000
		}
		hist = append(hist, day(at, k, wh, QualityOK))
	}
	if got := judge2(at, "EXPORT", 16_000, hist, 30, false); got != QualityAnomaly {
		t.Errorf("60 %% over the 2nd-highest OK reading: %s, want ANOMALY", got)
	}
	if got := judge2(at, "EXPORT", 15_000, hist, 30, false); got != QualityOK {
		t.Errorf("exactly 50 %% over the 2nd-highest: %s, want OK — the rule is MORE than 50 %%", got)
	}
	rank1 := shape2
	rank1.BaselineRank = 1
	got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV", CapacityW: capacity(100_000), IntervalMinutes: 15,
		Policy: always(rank1), FirstReading: at.Add(-30 * 24 * time.Hour), History: hist, Lat: benbanLat, Lng: benbanLng,
		Readings: []StoredReading{{T: at, Wh: 16_000, Quality: QualityOK}}})[0]
	if got != QualityOK {
		t.Errorf("rank 1 is the maximum, 20 000 Wh, and 16 000 is below it: %s, want OK", got)
	}
	// Fewer OK readings than the rank: the lowest of them is the baseline.
	if got := judge2(at, "EXPORT", 16_000, []StoredReading{day(at, 1, 10_000, QualityOK)}, 30, false); got != QualityAnomaly {
		t.Errorf("one OK reading of 10 000 and a rank of 2: %s, want ANOMALY against the one", got)
	}
}

// THE FLOOR: a rise is flagged only when it is also more than 5 % of capacity per interval, so a slot whose baseline
// is near zero — PV at dawn, a plant at night — stays judgeable. 1 000 Wh over a 100 Wh baseline is ten times it and
// 900 Wh, under the 1 250 Wh floor; 1 400 Wh is 1 300 Wh past it.
func TestTheSecondShapesFloorKeepsATinyBaselineJudgeable(t *testing.T) {
	at := time.Date(2026, 7, 20, 10, 15, 0, 0, time.UTC)
	hist := history(at, 14, 100)
	if got := judge2(at, "EXPORT", 1_000, hist, 30, false); got != QualityOK {
		t.Errorf("a rise of 900 Wh under the 1 250 Wh floor: %s, want OK", got)
	}
	if got := judge2(at, "EXPORT", 1_350, hist, 30, false); got != QualityOK {
		t.Errorf("a rise of exactly the floor: %s, want OK — the rule is MORE than the floor", got)
	}
	if got := judge2(at, "EXPORT", 1_400, hist, 30, false); got != QualityAnomaly {
		t.Errorf("a rise of 1 300 Wh past the 1 250 Wh floor and ×14 the baseline: %s, want ANOMALY", got)
	}
}

// THE LOOKBACK IS THE DIRECTION'S: 42 days for an IMPORT slot, 14 for an EXPORT one. A slot whose readings were
// 20 000 Wh from 15 to 42 days ago and 10 000 Wh since is judged against 20 000 on the IMPORT clock and against
// 10 000 on the EXPORT one. July, so the Cairo clock makes no change inside the window.
func TestTheSecondShapesLookbackIsTheDirections(t *testing.T) {
	at := time.Date(2026, 7, 20, 10, 15, 0, 0, time.UTC)
	var hist []StoredReading
	for k := 1; k <= 42; k++ {
		wh := int64(10_000)
		if k > 14 {
			wh = 20_000
		}
		hist = append(hist, day(at, k, wh, QualityOK))
	}
	if got := judge2(at, "IMPORT", 25_000, hist, 60, false); got != QualityOK {
		t.Errorf("IMPORT, 25 000 against the 42-day 2nd-highest of 20 000: %s, want OK", got)
	}
	if got := judge2(at, "EXPORT", 16_000, hist, 60, false); got != QualityAnomaly {
		t.Errorf("EXPORT, 16 000 against the 14-day 2nd-highest of 10 000: %s, want ANOMALY", got)
	}
}

// THE RE-ARM, and the limit it states: a slot whose last rolling_baseline_days hold no OK reading is not judged. So a
// sustained rise under the ceiling is held until those days hold only held readings, and then accepted — the reading
// is not judged by (b), lands OK and enters the baseline. (b) is a fault and spike detector, not a control against a
// level the holder persists in (BR-DEV-06; A6 §2).
func TestTheSecondShapeIsNotJudgedWhereTheReArmWindowHoldsNoOKReading(t *testing.T) {
	at := time.Date(2026, 7, 20, 10, 15, 0, 0, time.UTC)
	var hist []StoredReading
	for k := 1; k <= 14; k++ {
		if k <= 7 {
			hist = append(hist, day(at, k, 20_000, QualityAnomaly)) // a week of a step, held
		} else {
			hist = append(hist, day(at, k, 10_000, QualityOK))
		}
	}
	if got := judge2(at, "EXPORT", 20_000, hist, 30, false); got != QualityOK {
		t.Errorf("the slot's last 7 days hold no OK reading, so (b) does not judge: %s, want OK", got)
	}
	hist[6] = day(at, 7, 10_000, QualityOK) // one OK reading inside the window re-arms the slot
	if got := judge2(at, "EXPORT", 20_000, hist, 30, false); got != QualityAnomaly {
		t.Errorf("one OK reading in the window and the step judged against 10 000: %s, want ANOMALY", got)
	}
	// And the history the check waits for is unchanged: a device first read 6 days ago is not judged by (b).
	if got := judge2(at, "EXPORT", 24_000, history(at, 6, 1_000), 6, false); got != QualityOK {
		t.Errorf("under rolling_baseline_days of history: %s, want OK", got)
	}
}

// THE NIGHT CHECK (BR-DEV-06(c)): an EXPORT reading while the sun is below −3° for the whole interval, at the device's
// registered location, is flagged above 5 ‰ of capacity per interval — 125 Wh here. It needs no history. It does not
// apply to a battery or a point with one, to IMPORT, or to an interval the sun crosses −3° in.
func TestTheNightCheckFlagsExportWhileTheSunIsDown(t *testing.T) {
	midnight := time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC) // local midnight at Benban
	if got := judge2(midnight, "EXPORT", 126, nil, 0, false); got != QualityAnomaly {
		t.Errorf("126 Wh exported at midnight, no history: %s, want ANOMALY", got)
	}
	if got := judge2(midnight, "EXPORT", 125, nil, 0, false); got != QualityOK {
		t.Errorf("exactly the 125 Wh tolerance at midnight: %s, want OK", got)
	}
	if got := judge2(midnight, "EXPORT", 5_000, nil, 0, true); got != QualityOK {
		t.Errorf("a battery, or a point with one, exports at night: %s, want OK", got)
	}
	if got := judge2(midnight, "IMPORT", 5_000, nil, 0, false); got != QualityOK {
		t.Errorf("consumption at night is not the night check's: %s, want OK", got)
	}
	noon := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if got := judge2(noon, "EXPORT", 5_000, nil, 0, false); got != QualityOK {
		t.Errorf("export at noon: %s, want OK", got)
	}
	dawn := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	for m := dawn; m.Before(dawn.Add(45 * time.Minute)); m = m.Add(time.Minute) {
		if SolarElevation(m, benbanLat, benbanLng) >= NightElevationDeg {
			if got := judge2(m.Add(-7*time.Minute), "EXPORT", 5_000, nil, 0, false); got != QualityOK {
				t.Errorf("an interval the sun crosses −3° in: %s, want OK", got)
			}
			break
		}
	}
}

// A version judged by no shape — the first shape's keys alone, or a shape no version can state — is a check that cannot
// run, so the reading is held: at night, where the first shape would have skipped the night check, and by day, where it
// would have judged with no floor (decision-log E296, refined 2026-11-21).
func TestAVersionOfNoCurrentShapeIsHeld(t *testing.T) {
	odd := shape2
	odd.Shape = 3
	midnight := time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC)
	noon := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	for name, p := range map[string]QualityParams{"the first shape": firstShape, "shape 3": odd} {
		for _, at := range []time.Time{midnight, noon} {
			if got := JudgeQuality(QualityInput{Direction: "EXPORT", Technology: "SOLAR_PV", CapacityW: capacity(100_000), IntervalMinutes: 15,
				Policy: always(p), Lat: benbanLat, Lng: benbanLng, FirstReading: at.Add(-30 * 24 * time.Hour), History: history(at, 7, 100),
				Readings: []StoredReading{{T: at, Wh: 1, Quality: QualityOK}}})[0]; got != QualityAnomaly {
				t.Errorf("%s at %s: %s, want ANOMALY", name, at.Format(time.RFC3339), got)
			}
		}
	}
}

package quality

import (
	"testing"
	"time"
)

// A METER READ EVERY TEN MINUTES (BR-DEV-06, A4 §5.3). The checks take the interval's length as a parameter, and at
// ten minutes a device's energy per interval is not a whole number of Wh for most capacities: 100 kW over ten minutes
// is 16 666.67 Wh. These tests hold the three checks at that length, each at its boundary, where a rounded bound would
// differ from the exact one by a watt-hour.

// tenHistory is one OK ten-minute reading a day at the same UTC instant, `days` days back from at.
func tenHistory(at time.Time, days int, wh int64) []StoredReading {
	var out []StoredReading
	for k := 1; k <= days; k++ {
		out = append(out, StoredReading{T: at.Add(-time.Duration(k) * 24 * time.Hour), IntervalMinutes: 10, Wh: wh, Quality: QualityOK})
	}
	return out
}

// judgeTen judges one OK ten-minute reading of a 100 kW device at Benban against hist, the device first read
// firstDays days before.
func judgeTen(p QualityParams, direction string, at time.Time, wh int64, hist []StoredReading, firstDays int) string {
	return JudgeQuality(QualityInput{Direction: direction, Technology: techFor(direction), CapacityW: capacity(100_000),
		IntervalMinutes: 10, Policy: always(p), FirstReading: at.Add(-time.Duration(firstDays) * 24 * time.Hour),
		History: hist, Lat: benbanLat, Lng: benbanLng,
		Readings: []StoredReading{{T: at, Wh: wh, Quality: QualityOK}}})[0]
}

// BR-DEV-06(a) AT TEN MINUTES: 100 kW × 10 min × 1.3 is 21 666.67 Wh, so 21 666 Wh is under the ceiling and 21 667 Wh
// is over it. The arithmetic is exact: neither bound is rounded to the other.
func TestTheCeilingAtTenMinutesIsExact(t *testing.T) {
	for _, c := range []struct {
		wh   int64
		want bool
	}{{16_666, false}, {16_667, false}, {21_666, false}, {21_667, true}, {32_500, true}, {0, false}} {
		if got := OverCeiling(c.wh, 100_000, 10, 30); got != c.want {
			t.Errorf("OverCeiling(%d Wh, 100 kW, 10 min, 30%%) = %v, want %v", c.wh, got, c.want)
		}
	}
	// The same energy that is over the ceiling at ten minutes is under it at fifteen: the length decides.
	if OverCeiling(21_667, 100_000, 15, 30) {
		t.Error("21 667 Wh in fifteen minutes from a 100 kW device at 30% tolerance was flagged")
	}
	// A capacity whose ten-minute energy is whole has its boundary on it: 60 kW × 10 min × 1.3 = 13 000 Wh.
	if OverCeiling(13_000, 60_000, 10, 30) || !OverCeiling(13_001, 60_000, 10, 30) {
		t.Error("the ceiling of a 60 kW device at ten minutes is not 13 000 Wh")
	}
	noon := time.Date(2026, 7, 20, 10, 10, 0, 0, time.UTC)
	if got := judgeTen(defaults, "EXPORT", noon, 21_666, nil, 0); got != QualityOK {
		t.Errorf("21 666 Wh in ten minutes, no history: %s, want OK", got)
	}
	if got := judgeTen(defaults, "EXPORT", noon, 21_667, nil, 0); got != QualityAnomaly {
		t.Errorf("21 667 Wh in ten minutes, no history: %s, want ANOMALY", got)
	}
}

// BR-DEV-06(b) AT TEN MINUTES: THE SLOT IS THE TEN-MINUTE INTERVAL. The 10:10 reading is judged against the 10:10s of
// the days before, never against 10:00 or 10:20 beside it, and never against a reading of another length that starts
// at the same instant.
func TestATenMinuteReadingIsJudgedAgainstItsOwnTenMinuteSlot(t *testing.T) {
	at := time.Date(2026, 7, 20, 10, 10, 0, 0, time.UTC)
	var h []StoredReading
	for k := 1; k <= 7; k++ {
		d := at.Add(-time.Duration(k) * 24 * time.Hour)
		h = append(h,
			StoredReading{T: d.Add(-10 * time.Minute), IntervalMinutes: 10, Wh: 9_000, Quality: QualityOK}, // 10:00
			StoredReading{T: d, IntervalMinutes: 10, Wh: 1_000, Quality: QualityOK},                        // 10:10
			StoredReading{T: d.Add(10 * time.Minute), IntervalMinutes: 10, Wh: 9_000, Quality: QualityOK})  // 10:20
	}
	if got := judgeTen(defaults, "EXPORT", at, 1_500, h, 8); got != QualityOK {
		t.Errorf("1 500 Wh against a 10:10 baseline of 1 000: %s, want OK (exactly 50 %% over)", got)
	}
	if got := judgeTen(defaults, "EXPORT", at, 1_501, h, 8); got != QualityAnomaly {
		t.Errorf("1 501 Wh against a 10:10 baseline of 1 000: %s; the 9 000 Wh neighbours must not raise the slot's baseline", got)
	}
	// 10:30 is on both grids. Fifteen-minute history there is not the ten-minute reading's slot, so it has no baseline.
	half := time.Date(2026, 7, 20, 10, 30, 0, 0, time.UTC)
	if got := judgeTen(defaults, "EXPORT", half, 5_000, history(half, 7, 10), 8); got != QualityOK {
		t.Errorf("fifteen-minute history judged a ten-minute reading: %s", got)
	}
	// ...and ten-minute history there is.
	if got := judgeTen(defaults, "EXPORT", half, 5_000, tenHistory(half, 7, 10), 8); got != QualityAnomaly {
		t.Errorf("ten-minute history did not judge a ten-minute reading: %s", got)
	}
	// Under seven days of history the change check does not run, at any length.
	if got := judgeTen(defaults, "EXPORT", half, 5_000, tenHistory(half, 6, 10), 6); got != QualityOK {
		t.Errorf("a spike with six days of history: %s, want OK", got)
	}
}

// A WHOLE TEN-MINUTE DAY IN ONE SUBMISSION: 144 readings judged against seven days of 144 slots. One interval that
// spikes is held, and the 143 around it are not: every reading meets its own slot's baseline and no other's.
func TestATenMinuteDayIsJudgedSlotBySlot(t *testing.T) {
	day := time.Date(2026, 7, 20, 0, 0, 0, 0, time.UTC)
	slotWh := func(i int) int64 { return 500 + 10*int64(i) } // every slot of the day its own level
	var hist []StoredReading
	for k := 1; k <= 7; k++ {
		for i := 0; i < 144; i++ {
			hist = append(hist, StoredReading{T: day.Add(-time.Duration(k)*24*time.Hour + time.Duration(i)*10*time.Minute),
				IntervalMinutes: 10, Wh: slotWh(i), Quality: QualityOK})
		}
	}
	const spike = 61 // 10:10
	var readings []StoredReading
	for i := 0; i < 144; i++ {
		wh := slotWh(i)
		if i == spike {
			wh = 2 * slotWh(i)
		}
		readings = append(readings, StoredReading{T: day.Add(time.Duration(i) * 10 * time.Minute), Wh: wh, Quality: QualityOK})
	}
	// IMPORT, so the night check judges nothing and the slot clock is Africa/Cairo: the day's slots still pair off.
	got := JudgeQuality(QualityInput{Direction: "IMPORT", Technology: "NONE", CapacityW: capacity(100_000), IntervalMinutes: 10,
		Policy: always(defaults), FirstReading: day.Add(-8 * 24 * time.Hour), History: hist, Readings: readings})
	if len(got) != 144 {
		t.Fatalf("%d verdicts for 144 readings", len(got))
	}
	for i, v := range got {
		want := QualityOK
		if i == spike {
			want = QualityAnomaly
		}
		if v != want {
			t.Errorf("the reading at %s is %s, want %s", readings[i].T.Format("15:04"), v, want)
		}
	}
}

// THE FLOOR AT TEN MINUTES (BR-DEV-06(b)): 5 % of 100 kW × 10 min is 833.33 Wh. Over a baseline of 100 Wh a rise of
// 833 Wh is under the floor and a rise of 834 Wh is over it, though both are many times the baseline.
func TestTheFloorAtTenMinutesIsExact(t *testing.T) {
	at := time.Date(2026, 7, 20, 10, 10, 0, 0, time.UTC)
	h := tenHistory(at, 14, 100)
	if got := judgeTen(shape2, "EXPORT", at, 933, h, 15); got != QualityOK {
		t.Errorf("a rise of 833 Wh over a 100 Wh baseline: %s, want OK (under the 833.33 Wh floor)", got)
	}
	if got := judgeTen(shape2, "EXPORT", at, 934, h, 15); got != QualityAnomaly {
		t.Errorf("a rise of 834 Wh over a 100 Wh baseline: %s, want ANOMALY", got)
	}
	if OverFloor(933, 100, 100_000, 10, 5) || !OverFloor(934, 100, 100_000, 10, 5) {
		t.Error("the floor of a 100 kW device at ten minutes and 5 % is not between a rise of 833 and 834 Wh")
	}
}

// BR-DEV-06(c) AT TEN MINUTES: the night tolerance is 5 ‰ of 100 kW × 10 min, 83.33 Wh, so 83 Wh exported at midnight
// passes and 84 Wh is held; and night is the whole ten minutes, so an interval the sun crosses −3° in is not night.
func TestTheNightCheckAtTenMinutes(t *testing.T) {
	if OverNightTolerance(83, 100_000, 10, 5) || !OverNightTolerance(84, 100_000, 10, 5) {
		t.Error("the night tolerance of a 100 kW device at ten minutes is not between 83 and 84 Wh")
	}
	midnight := time.Date(2026, 12, 21, 22, 0, 0, 0, time.UTC) // local midnight at Benban
	if got := judgeTen(shape2, "EXPORT", midnight, 83, nil, 0); got != QualityOK {
		t.Errorf("83 Wh exported in ten minutes at midnight: %s, want OK", got)
	}
	if got := judgeTen(shape2, "EXPORT", midnight, 84, nil, 0); got != QualityAnomaly {
		t.Errorf("84 Wh exported in ten minutes at midnight: %s, want ANOMALY", got)
	}
	if got := judgeTen(shape2, "IMPORT", midnight, 5_000, nil, 0); got != QualityOK {
		t.Errorf("consumption at night is not the night check's: %s, want OK", got)
	}
	// The sun at Benban crosses −3° between 04:00 and 04:45 UTC on 21 December 2026.
	var cross time.Time
	for m := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC); m.Before(time.Date(2026, 12, 21, 4, 45, 0, 0, time.UTC)); m = m.Add(time.Minute) {
		if SolarElevation(m, benbanLat, benbanLng) >= NightElevationDeg {
			cross = m
			break
		}
	}
	if cross.IsZero() {
		t.Fatal("the crossing of −3° was not found")
	}
	for _, c := range []struct {
		name  string
		start time.Time
		want  bool
	}{
		{"ten minutes ending the minute before the crossing", cross.Add(-11 * time.Minute), true},
		{"ten minutes whose end is the crossing minute", cross.Add(-10 * time.Minute), false},
		{"ten minutes straddling the crossing", cross.Add(-5 * time.Minute), false},
		{"ten minutes after it", cross, false},
	} {
		if got := SunDownThroughout(c.start, 10, benbanLat, benbanLng); got != c.want {
			t.Errorf("%s (%s): sun down throughout = %v, want %v", c.name, c.start.Format(time.RFC3339), got, c.want)
		}
	}
	// On the ten-minute grid: the last interval wholly before the crossing is night and is held; the next is not night.
	grid := cross.Truncate(10 * time.Minute)
	last := grid.Add(-10 * time.Minute)
	if grid.Equal(cross) {
		last = grid.Add(-20 * time.Minute) // an interval ending on the crossing minute includes it
	}
	if got := judgeTen(shape2, "EXPORT", last, 5_000, nil, 0); got != QualityAnomaly {
		t.Errorf("5 000 Wh in the last ten minutes of night (%s): %s, want ANOMALY", last.Format("15:04"), got)
	}
	if got := judgeTen(shape2, "EXPORT", last.Add(10*time.Minute), 5_000, nil, 0); got != QualityOK {
		t.Errorf("5 000 Wh in the ten minutes the sun crosses −3° in or after (%s): %s, want OK", last.Add(10*time.Minute).Format("15:04"), got)
	}
}

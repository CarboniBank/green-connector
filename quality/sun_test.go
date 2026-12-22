package quality

import (
	"math"
	"testing"
	"time"
)

// THE SOLAR ELEVATION IS NOAA'S FORMULA, AND THESE ARE ITS GOLDEN VECTORS (BR-DEV-06(c); A4 §5.3). Each figure was
// computed by a second implementation of the same text, written separately in Python from NOAA's published text
// (*General Solar Position Calculations*, NOAA Global Monitoring Division), and the
// two sunrise rows were cross-checked against NOAA's own sunrise equation on the same page: Cairo's sunrise on
// 21 June 2026 is 02:53.9 UTC, Benban's on 21 December 2026 is 04:28.3 UTC. A4 §5.3 publishes the same rows, so a
// verifier reproduces a night verdict from the spec alone.
func TestSolarElevationIsNOAAsFormula(t *testing.T) {
	for _, c := range []struct {
		name     string
		at       string
		lat, lng float64
		want     float64
	}{
		{"Cairo near solar noon, June solstice", "2026-06-21T10:00:00Z", 30.0444, 31.2357, 83.357440640},
		{"Cairo before dawn, June solstice", "2026-06-21T02:00:00Z", 30.0444, 31.2357, -10.758727519},
		{"Benban before dawn, December solstice", "2026-12-21T04:00:00Z", 24.4553, 32.7397, -6.668721487},
		{"Benban after sunrise, December solstice", "2026-12-21T04:45:00Z", 24.4553, 32.7397, 2.612195878},
		{"Cairo near midnight, March equinox", "2026-03-20T22:00:00Z", 30.0444, 31.2357, -60.242871916},
		{"Helwan, 16:00 on the Cairo clock in November", "2026-11-03T14:00:00Z", 29.8500, 31.3342, 12.769609634},
		{"a leap day, whose year has 366 days", "2028-02-29T12:30:00Z", 30.0444, 31.2357, 38.965676168},
	} {
		at, err := time.Parse(time.RFC3339, c.at)
		if err != nil {
			t.Fatal(err)
		}
		if got := SolarElevation(at, c.lat, c.lng); math.Abs(got-c.want) > 1e-6 {
			t.Errorf("%s: elevation %.9f°, NOAA's formula gives %.9f°", c.name, got, c.want)
		}
	}
}

// NIGHT IS THE WHOLE INTERVAL: the sun below −3° at every whole UTC minute from the interval's start to its end,
// both included. An interval in which the sun crosses −3° is not night, in either direction.
func TestSunDownThroughoutTheInterval(t *testing.T) {
	const lat, lng = 24.4553, 32.7397 // Benban
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	// On 21 December 2026 the sun at Benban crosses −3° between 04:00 (−6.67°) and 04:45 (+2.61°).
	var cross time.Time
	for m := at("2026-12-21T04:00:00Z"); m.Before(at("2026-12-21T04:45:00Z")); m = m.Add(time.Minute) {
		if SolarElevation(m, lat, lng) >= NightElevationDeg {
			cross = m
			break
		}
	}
	if cross.IsZero() {
		t.Fatal("the vector's crossing of −3° was not found")
	}
	for _, c := range []struct {
		name    string
		start   time.Time
		minutes int
		want    bool
	}{
		{"an interval ending before the crossing", cross.Add(-16 * time.Minute), 15, true},
		{"an interval whose end is the crossing minute", cross.Add(-15 * time.Minute), 15, false},
		{"an interval straddling the crossing", cross.Add(-7 * time.Minute), 15, false},
		{"an interval in full daylight", at("2026-12-21T09:00:00Z"), 60, false},
		{"an hour at local midnight", at("2026-12-21T22:00:00Z"), 60, true},
	} {
		if got := SunDownThroughout(c.start, c.minutes, lat, lng); got != c.want {
			t.Errorf("%s (%s, %d min): sun down throughout = %v, want %v", c.name, c.start.Format(time.RFC3339), c.minutes, got, c.want)
		}
	}
}

// The tolerance is exact integer arithmetic, as the ceiling is: energy_wh × 60000 > capacity_w × interval × permille.
func TestOverNightTolerance(t *testing.T) {
	// 1 MW for 15 minutes is 250 000 Wh; 5 ‰ of it is 1 250 Wh.
	if OverNightTolerance(1250, 1_000_000, 15, 5) {
		t.Error("exactly the tolerance was flagged")
	}
	if !OverNightTolerance(1251, 1_000_000, 15, 5) {
		t.Error("one watt-hour past the tolerance was not flagged")
	}
	if !OverNightTolerance(1, 1_000_000, 15, 0) {
		t.Error("a tolerance of zero admitted a positive reading")
	}
	if OverNightTolerance(0, 1_000_000, 15, 0) {
		t.Error("a zero reading was flagged at a tolerance of zero")
	}
}

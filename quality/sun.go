package quality

import (
	"math"
	"math/big"
	"time"
)

// NightElevationDeg is BR-DEV-06(c)'s threshold: the sun is "down" below −3°. Three degrees under the horizon leaves
// margin for twilight's diffuse light, which a panel converts, and for the formula's own approximation (decision-log
// E296). It is a rule of the check, not a scheme parameter: the tolerance is the parameter.
const NightElevationDeg = -3.0

// SolarElevation is the sun's elevation in degrees at the instant t, seen from (lat, lng) in degrees, north and east
// positive — NOAA Global Monitoring Division's "General Solar Position Calculations", term for term (A4 §5.3, which
// pins it; the instrument is held in the reference library). Deterministic and offline: no network, no ephemeris, no
// table, nothing but the instant and the place.
//
//   - γ = 2π / D × (day_of_year − 1 + (hour − 12) / 24), D = 366 in a leap year and 365 otherwise, `hour` the UTC hour
//     as a fraction (hour + minute / 60 + second / 3600);
//   - eqtime = 229.18 × (0.000075 + 0.001868 cos γ − 0.032077 sin γ − 0.014615 cos 2γ − 0.040849 sin 2γ), in minutes;
//   - decl = 0.006918 − 0.399912 cos γ + 0.070257 sin γ − 0.006758 cos 2γ + 0.000907 sin 2γ − 0.002697 cos 3γ +
//     0.00148 sin 3γ, in radians;
//   - tst = hour × 60 + minute + second / 60 + eqtime + 4 × lng, in minutes (the time zone is UTC, so its term is 0);
//   - ha = tst / 4 − 180, in degrees;
//   - cos φ = sin lat sin decl + cos lat cos decl cos ha, clamped to [−1, 1]; elevation = 90° − φ.
//
// Accurate to a few tenths of a degree, which is what the −3° margin is for.
func SolarElevation(t time.Time, lat, lng float64) float64 {
	t = t.UTC()
	days := 365.0
	if y := t.Year(); (y%4 == 0 && y%100 != 0) || y%400 == 0 {
		days = 366
	}
	hour := float64(t.Hour()) + float64(t.Minute())/60 + float64(t.Second())/3600
	g := 2 * math.Pi / days * (float64(t.YearDay()-1) + (hour-12)/24)
	eqtime := 229.18 * (0.000075 + 0.001868*math.Cos(g) - 0.032077*math.Sin(g) - 0.014615*math.Cos(2*g) - 0.040849*math.Sin(2*g))
	decl := 0.006918 - 0.399912*math.Cos(g) + 0.070257*math.Sin(g) - 0.006758*math.Cos(2*g) + 0.000907*math.Sin(2*g) -
		0.002697*math.Cos(3*g) + 0.00148*math.Sin(3*g)
	tst := float64(t.Hour())*60 + float64(t.Minute()) + float64(t.Second())/60 + eqtime + 4*lng
	ha := (tst/4 - 180) * math.Pi / 180
	la := lat * math.Pi / 180
	c := math.Sin(la)*math.Sin(decl) + math.Cos(la)*math.Cos(decl)*math.Cos(ha)
	c = math.Max(-1, math.Min(1, c))
	return 90 - math.Acos(c)*180/math.Pi
}

// SunDownThroughout is BR-DEV-06(c)'s "the sun is down for the whole interval": the elevation is below
// NightElevationDeg at every whole UTC minute from the interval's start to its end, both included. Elevation moves
// monotonically between sunrise and sunset, so the minutes catch every crossing of the threshold an interval holds.
func SunDownThroughout(start time.Time, intervalMinutes int, lat, lng float64) bool {
	first := start.UTC().Truncate(time.Minute)
	if first.Before(start.UTC()) {
		first = first.Add(time.Minute)
	}
	end := start.UTC().Add(time.Duration(intervalMinutes) * time.Minute)
	for m := first; !m.After(end); m = m.Add(time.Minute) {
		if SolarElevation(m, lat, lng) >= NightElevationDeg {
			return false
		}
	}
	return true
}

// OverNightTolerance is BR-DEV-06(c)'s test: energy_wh > capacity_w × interval_minutes / 60 × permille / 1000,
// evaluated exactly as the ceiling is — both sides multiplied by 60 000, in arbitrary precision.
func OverNightTolerance(energyWh, capacityW int64, intervalMinutes int, permille int64) bool {
	lhs := new(big.Int).Mul(big.NewInt(energyWh), big.NewInt(60000))
	rhs := new(big.Int).Mul(big.NewInt(capacityW), big.NewInt(int64(intervalMinutes)))
	rhs.Mul(rhs, big.NewInt(permille))
	return lhs.Cmp(rhs) > 0
}

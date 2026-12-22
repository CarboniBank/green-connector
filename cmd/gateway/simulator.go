package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/CarboniBank/green-connector/quality"
)

// THE LIVE SIMULATOR — the demo instance's source, a NAMED STAND-IN (A4 §5.5, decision-log E288): logged at startup,
// declared in the deployment's stand-ins file so the server's /ready lists it, and refused on mainnet.
//
// Its readings are a pure function of the meter, the direction and the interval's start, so a re-run carries the same
// readings, under a fresh secret, and the door answers a re-send `200` with the original batch (A4 §5.1), and a
// backfilled hour carries the register the meter would have read. Two profiles:
//
//   - `solar` (EXPORT): Cairo's sun — the sine of its elevation at the interval's midpoint, by date and time (NOAA's
//     approximation), tapered over the first and last hour of a FIXED window, 05:30–14:30 UTC, and zero outside it.
//     The window is the shortest day's, fixed rather than following sunrise and sunset, because BR-DEV-06(b)'s upward
//     check flags any positive reading in a slot whose trailing mean is zero: a window that widened with the season
//     would flag the first reading of each newly sunlit slot. Inside it the sun is up on every day of the year.
//   - `factory` (IMPORT): a working-day load on Egypt's civil clock — a night base, a morning ramp, a working day, an
//     evening ramp — with Fridays and Saturdays lower, at a ratio that keeps a working day inside BR-DEV-06(b)'s bound
//     even against a week holding only weekend days.
//
// Light noise, ±4 % (solar) and ±3 % (factory), from a hash of the interval, never from a random source. Every value
// stays below the capacity ceiling without the tolerance BR-DEV-06(a) allows, so an ordinary hour is never held; the
// tests run BR-DEV-06's own judge (quality.JudgeQuality) over years of these readings to prove it.
type simSource struct {
	origin   time.Time
	interval int
	meters   map[Series]simMeter
	series   []Series
	cursor   map[Series]simCursor
}

type simMeter struct {
	MeterID          string `json:"meter_id"`
	Direction        string `json:"direction"`
	Profile          string `json:"profile"`
	CapacityW        int64  `json:"capacity_w"`
	RegisterOriginWh int64  `json:"register_origin_wh"`
}

type simCursor struct {
	t time.Time
	r int64
}

type simConfig struct {
	// Origin is the first interval the simulator holds; the register reads RegisterOriginWh there.
	Origin          string     `json:"origin"`
	IntervalMinutes int        `json:"interval_minutes"`
	Meters          []simMeter `json:"meters"`
}

// The model's constants (decision-log E288).
const (
	// Cairo, as the solar model places every simulated site.
	cairoLatDeg = 30.0444
	cairoLonDeg = 31.2357

	solarPeak  = 0.80 // of capacity, at a sine of 1
	solarNoise = 0.04
	// The fixed generation window, minutes of the UTC day: 05:30–14:30, centred on Cairo's mean solar noon (≈09:55).
	solarWindowStart = 5*60 + 30
	solarWindowEnd   = 14*60 + 30
	solarTaper       = 60 // minutes over which output rises from, and falls to, the window's edges

	factoryBase    = 0.30 // of capacity, at night
	factoryDay     = 0.65 // of capacity, a working day's daytime
	factoryWeekend = 0.80 // Friday's and Saturday's daytime, as a share of a working day's
	factoryNoise   = 0.03
)

func openSimulator(path string) (*simSource, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-simulator-config: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c simConfig
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("-simulator-config %s: %w", path, err)
	}
	origin, err := time.Parse(time.RFC3339, c.Origin)
	if err != nil || !origin.Truncate(time.Hour).Equal(origin) {
		return nil, fmt.Errorf("-simulator-config %s: origin %q must be an RFC 3339 instant on the hour", path, c.Origin)
	}
	if c.IntervalMinutes <= 0 || 60%c.IntervalMinutes != 0 {
		return nil, fmt.Errorf("-simulator-config %s: interval_minutes %d must divide 60", path, c.IntervalMinutes)
	}
	s := &simSource{origin: origin.UTC(), interval: c.IntervalMinutes, meters: map[Series]simMeter{}, cursor: map[Series]simCursor{}}
	for _, m := range c.Meters {
		k := Series{Meter: m.MeterID, Direction: m.Direction}
		switch {
		case m.MeterID == "":
			return nil, fmt.Errorf("-simulator-config %s: a meter has no meter_id", path)
		case m.Profile == "solar" && m.Direction != "EXPORT", m.Profile == "factory" && m.Direction != "IMPORT":
			return nil, fmt.Errorf("-simulator-config %s: %s: the %s profile is %s only", path, k,
				m.Profile, map[string]string{"solar": "EXPORT", "factory": "IMPORT"}[m.Profile])
		case m.Profile != "solar" && m.Profile != "factory":
			return nil, fmt.Errorf("-simulator-config %s: %s: profile %q, want solar or factory", path, k, m.Profile)
		case m.CapacityW <= 0 || m.RegisterOriginWh < 0:
			return nil, fmt.Errorf("-simulator-config %s: %s needs a positive capacity_w and a register_origin_wh ≥ 0", path, k)
		}
		if _, dup := s.meters[k]; dup {
			return nil, fmt.Errorf("-simulator-config %s names %s twice", path, k)
		}
		s.meters[k] = m
		s.series = append(s.series, k)
	}
	if len(s.series) == 0 {
		return nil, fmt.Errorf("-simulator-config %s names no meter", path)
	}
	return s, nil
}

func (s *simSource) Name() string     { return "simulator" }
func (s *simSource) Series() []Series { return s.series }

func (s *simSource) First(k Series) (time.Time, bool, error) {
	_, ok := s.meters[k]
	return s.origin, ok, nil
}

func (s *simSource) Intervals(k Series, from, to time.Time) ([]Interval, error) {
	m, ok := s.meters[k]
	if !ok {
		return nil, fmt.Errorf("the simulator holds no %s", k)
	}
	step := time.Duration(s.interval) * time.Minute
	t := from.UTC().Truncate(step)
	if t.Before(from) {
		t = t.Add(step)
	}
	if t.Before(s.origin) {
		t = s.origin
	}
	var out []Interval
	reg := s.registerAt(k, t)
	for ; t.Before(to); t = t.Add(step) {
		wh := s.wh(m, t)
		reg += wh
		out = append(out, Interval{Start: t, Minutes: s.interval, Wh: wh, RegisterEndWh: reg, Flags: []string{}})
	}
	if len(out) > 0 {
		s.cursor[k] = simCursor{t: t, r: reg}
	}
	return out, nil
}

// registerAt is the register at instant t: the origin's reading plus every interval's energy since the origin. It is
// summed from a cursor the last call left, so a run walking hours forward costs one pass.
func (s *simSource) registerAt(k Series, t time.Time) int64 {
	m := s.meters[k]
	c, ok := s.cursor[k]
	if !ok || c.t.After(t) {
		c = simCursor{t: s.origin, r: m.RegisterOriginWh}
	}
	step := time.Duration(s.interval) * time.Minute
	for ; c.t.Before(t); c.t = c.t.Add(step) {
		c.r += s.wh(m, c.t)
	}
	s.cursor[k] = c
	return c.r
}

// wh is the interval's energy, whole Wh.
func (s *simSource) wh(m simMeter, start time.Time) int64 {
	mid := start.Add(time.Duration(s.interval) * time.Minute / 2)
	full := float64(m.CapacityW) * float64(s.interval) / 60 // Wh at nameplate over the interval
	var share, amp float64
	switch m.Profile {
	case "solar":
		share, amp = solarPeak*solarShape(mid), solarNoise
	case "factory":
		share, amp = factoryShape(mid), factoryNoise
	}
	if share <= 0 {
		return 0
	}
	return int64(math.Round(full * share * (1 + amp*noise(m, start))))
}

// solarShape is the share of the solar peak at instant t: the sine of Cairo's solar elevation, tapered at the edges
// of the fixed window and zero outside it.
func solarShape(t time.Time) float64 {
	u := t.UTC()
	min := float64(u.Hour()*60+u.Minute()) + float64(u.Second())/60
	if min < solarWindowStart || min >= solarWindowEnd {
		return 0
	}
	edge := math.Min(min-solarWindowStart, solarWindowEnd-min)
	taper := 1.0
	if edge < solarTaper {
		taper = math.Pow(math.Sin(math.Pi/2*edge/solarTaper), 2)
	}
	return math.Max(0, solarSine(u)) * taper
}

// solarSine is the sine of the sun's elevation over Cairo at instant t (UTC), by NOAA's general solar position
// approximation: the fractional year, the equation of time and the declination, then the hour angle.
func solarSine(t time.Time) float64 {
	doy := float64(t.YearDay())
	days := 365.0
	if y := t.Year(); y%4 == 0 && (y%100 != 0 || y%400 == 0) {
		days = 366
	}
	hour := float64(t.Hour()) + float64(t.Minute())/60 + float64(t.Second())/3600
	g := 2 * math.Pi / days * (doy - 1 + (hour-12)/24)
	eqtime := 229.18 * (0.000075 + 0.001868*math.Cos(g) - 0.032077*math.Sin(g) - 0.014615*math.Cos(2*g) - 0.040849*math.Sin(2*g))
	decl := 0.006918 - 0.399912*math.Cos(g) + 0.070257*math.Sin(g) - 0.006758*math.Cos(2*g) + 0.000907*math.Sin(2*g) -
		0.002697*math.Cos(3*g) + 0.00148*math.Sin(3*g)
	tst := hour*60 + eqtime + 4*cairoLonDeg // true solar time, minutes
	ha := (tst/4 - 180) * math.Pi / 180
	lat := cairoLatDeg * math.Pi / 180
	return math.Sin(lat)*math.Sin(decl) + math.Cos(lat)*math.Cos(decl)*math.Cos(ha)
}

// factoryShape is the share of capacity a factory draws at instant t, on Egypt's civil clock (the IMPORT slot clock,
// BR-DEV-06, decision-log E49): its base at night, ramping 06:00–08:00 to its daytime level, holding to 17:00, ramping
// down to its base by 20:00; Fridays and Saturdays draw less by day.
func factoryShape(t time.Time) float64 {
	loc, _ := quality.SlotClock("IMPORT")
	l := t.In(loc)
	day := factoryDay
	if wd := l.Weekday(); wd == time.Friday || wd == time.Saturday {
		day *= factoryWeekend
	}
	m := float64(l.Hour()*60+l.Minute()) + float64(l.Second())/60
	switch {
	case m < 6*60 || m >= 20*60:
		return factoryBase
	case m < 8*60:
		return factoryBase + (day-factoryBase)*(m-6*60)/120
	case m < 17*60:
		return day
	default:
		return day - (day-factoryBase)*(m-17*60)/180
	}
}

// noise is a deterministic value in [-1, 1) for the interval: SHA-256 over the meter, the direction and the start.
func noise(m simMeter, start time.Time) float64 {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d", m.MeterID, m.Direction, start.Unix())))
	u := float64(binary.BigEndian.Uint64(h[:8])>>11) / (1 << 53)
	return 2*u - 1
}

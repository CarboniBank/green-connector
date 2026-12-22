package quality

import (
	_ "embed"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"
)

// Carboni's quality verdicts (A1 `meter_readings.quality_status`).
const (
	QualityOK       = "OK"
	QualityAnomaly  = "ANOMALY"
	QualityRejected = "REJECTED"
)

// QualityParams are the quality checks' parameters as one version of the scheme's rule set states them, and the shape
// its keys select.
//
// THEY ARE READ FROM THE VERSION COVERING THE READING'S PRODUCTION HOUR, never from the rule set in force today: a
// certificate commits to the version its hour was judged under, so the thresholds a reading was judged against are the
// ones its certificate names.
type QualityParams struct {
	CapacityTolerancePct int64 // the ceiling
	RollingDeviationPct  int64 // the change check
	RollingBaselineDays  int64 // the change check: the history the check waits for, and its re-arm window
	// Shape is CurrentQualityShape for every rule set the registry reads. A reading is judged by no other: under a value
	// of any other shape it is held, never judged.
	Shape                  int
	BaselineRank           int64 // the change check: the baseline is the rank-th highest OK reading of the slot
	LookbackImportDays     int64 // the change check: the lookback of an IMPORT slot
	LookbackExportDays     int64 // the change check: the lookback of an EXPORT slot
	FloorPct               int64 // the change check: a rise is flagged only above this share of capacity per interval
	NightTolerancePermille int64 // the night check: the most an EXPORT reading may state while the sun is down, in ‰ of capacity
}

// CurrentQualityShape is the change check's shape: the one a rule set is cut in and the one every reader judges by. A
// QualityParams of any other shape judges nothing.
const CurrentQualityShape = 2

// LookbackDays is the lookback of the given direction's slot; 0 for any other.
func (q QualityParams) LookbackDays(direction string) int64 {
	switch direction {
	case "IMPORT":
		return q.LookbackImportDays
	case "EXPORT":
		return q.LookbackExportDays
	}
	return 0
}

// OverCeiling is BR-DEV-06(a): energy_wh > capacity_w × interval_minutes / 60 × (1 + tol / 100),
// evaluated exactly — both sides multiplied by 6000, in arbitrary precision, so no rounding and
// no overflow decides a verdict.
func OverCeiling(energyWh, capacityW int64, intervalMinutes int, tolerancePct int64) bool {
	lhs := new(big.Int).Mul(big.NewInt(energyWh), big.NewInt(6000))
	rhs := new(big.Int).Mul(big.NewInt(capacityW), big.NewInt(int64(intervalMinutes)))
	rhs.Mul(rhs, big.NewInt(100+tolerancePct))
	return lhs.Cmp(rhs) > 0
}

// OverBaseline is BR-DEV-06(b)'s comparison: energy_wh > mean × (1 + dev / 100), with the mean
// kept as sum / n so the test is exact — the rank-th highest reading as sum = that reading, n = 1. UPWARD ONLY — a reading below its baseline is never flagged, whatever the distance (E12:
// a cloudy morning is weather, not fabrication).
func OverBaseline(energyWh, baselineSum, baselineN, deviationPct int64) bool {
	if baselineN <= 0 {
		return false
	}
	lhs := new(big.Int).Mul(big.NewInt(energyWh), big.NewInt(100))
	lhs.Mul(lhs, big.NewInt(baselineN))
	rhs := new(big.Int).Mul(big.NewInt(baselineSum), big.NewInt(100+deviationPct))
	return lhs.Cmp(rhs) > 0
}

// StoredReading is one row the change check may count: a reading of the same device and
// direction, with the verdict it currently carries.
type StoredReading struct {
	T               time.Time
	IntervalMinutes int
	Wh              int64
	Quality         string
}

// The Africa/Cairo zone as one pinned IANA tz release compiles it (zoneinfo/README.md). It is loaded
// from these bytes and nowhere else — not the host's zoneinfo, not ZONEINFO, not the toolchain's
// bundled copy — so the clock a reading is judged on changes only with a reviewed update to the
// vendored file (BR-DEV-06, decision-log E49).
var (
	//go:embed zoneinfo/Africa_Cairo
	cairoTZif []byte
	//go:embed zoneinfo/version
	tzRelease string
)

// civilClock is Egypt's civil time, named explicitly — never the host's or the session's zone —
// because a factory's load follows the clock on its wall, daylight saving included (BR-DEV-06,
// decision-log E49).
var civilClock = mustLoadCivilClock()

func mustLoadCivilClock() *time.Location {
	loc, err := time.LoadLocationFromTZData("Africa/Cairo", cairoTZif)
	if err != nil {
		// A binary that cannot name Egypt's clock must not judge a reading on another.
		panic(fmt.Sprintf("measure: loading the vendored Africa/Cairo zone (tz %s): %v", TZRelease(), err))
	}
	return loc
}

// TZRelease is the IANA tz release the vendored Africa/Cairo data was compiled from, e.g. "2026d".
func TZRelease() string { return strings.TrimSpace(tzRelease) }

// NextCivilTransition is the first Africa/Cairo clock change after t as the vendored data states it,
// with the UTC offset in seconds on either side of it. ok is false when the data states none.
func NextCivilTransition(t time.Time) (at time.Time, offsetBefore, offsetAfter int, ok bool) {
	l := t.In(civilClock)
	_, end := l.ZoneBounds()
	if end.IsZero() {
		return time.Time{}, 0, 0, false
	}
	_, offsetBefore = l.Zone()
	_, offsetAfter = end.In(civilClock).Zone()
	return end, offsetBefore, offsetAfter, true
}

// CivilClockAttrs is what server and worker log at startup about the IMPORT slot clock: the vendored
// tz release and Africa/Cairo's next clock change after now as that data computes it, so a deployment
// shows which rule set it judges readings under before it judges one.
func CivilClockAttrs(now time.Time) []any {
	attrs := []any{"zone", civilClock.String(), "tz_release", TZRelease()}
	at, before, after, ok := NextCivilTransition(now)
	if !ok {
		return append(attrs, "next_transition", "none stated")
	}
	return append(attrs,
		"next_transition", at.UTC().Format(time.RFC3339),
		"next_transition_local", at.In(civilClock).Format("2006-01-02 15:04 MST"),
		"offset_before", fmt.Sprintf("%+d", before/3600), "offset_after", fmt.Sprintf("%+d", after/3600))
}

// SlotClock is the clock BR-DEV-06(b)'s slot is read on, by direction (decision-log E49): an IMPORT
// reading's slot is its Africa/Cairo wall-clock start, because consumption follows civil time; an
// EXPORT reading's is its UTC instant, because the sun keeps no daylight saving. false for any
// other direction, which the door refuses before a verdict is reached (A4 §5.3).
func SlotClock(direction string) (*time.Location, bool) {
	switch direction {
	case "IMPORT":
		return civilClock, true
	case "EXPORT":
		return time.UTC, true
	}
	return nil, false
}

// wallClock is t's date and time as a clock on loc shows it, carried in a UTC value so that
// calendar arithmetic on it is plain: two instants that read the same on that clock — the two
// passes through a fall-back hour — share one wall-clock value, and a wall-clock time the clock
// skipped at a spring-forward is the wall clock of no instant at all. On UTC it is t itself.
func wallClock(t time.Time, loc *time.Location) time.Time {
	l := t.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), l.Minute(), l.Second(), l.Nanosecond(), time.UTC)
}

// OverFloor is the second shape's floor: the rise energy_wh − baseline exceeds floor_pct % of capacity_w ×
// interval_minutes / 60 — both sides multiplied by 6000, exactly, as the ceiling is.
func OverFloor(energyWh, baselineWh, capacityW int64, intervalMinutes int, floorPct int64) bool {
	lhs := new(big.Int).Mul(big.NewInt(energyWh-baselineWh), big.NewInt(6000))
	rhs := new(big.Int).Mul(big.NewInt(capacityW), big.NewInt(int64(intervalMinutes)))
	rhs.Mul(rhs, big.NewInt(floorPct))
	return lhs.Cmp(rhs) > 0
}

// QualityInput is everything BR-DEV-06's computed checks read for one submission.
type QualityInput struct {
	// Direction is the submission's, and chooses the slot clock (SlotClock).
	Direction string
	// Technology is `devices.technology`, a closed domain (A1 `chk_dev_technology`). It decides whether the night check
	// (NightCheckApplies) and the change check (ChangeCheckApplies) judge the reading at all — BR-DEV-06(b) and (c),
	// decision-log E320.
	Technology string
	// CapacityW is `devices.capacity_w`, required positive on every device (US-03, A1
	// `chk_dev_capacity`); nil or non-positive means the ceiling cannot be evaluated.
	CapacityW       *int64
	IntervalMinutes int
	// Policy resolves the parameters in force at a production hour; false when no version
	// covers it or the covering version does not state them.
	Policy func(productionHour time.Time) (QualityParams, bool)
	// FirstReading is the device's earliest stored reading in this direction — the history the
	// change check waits for. The submission's own rows count: they are stored when this runs.
	FirstReading time.Time
	// History is every stored reading of the device and direction the baselines can reach,
	// the submission's own rows included.
	History []StoredReading
	// Readings is the submission, each with the verdict translated from the operator's flags.
	Readings []StoredReading
	// Lat and Lng are the device's registered location (`devices.location_lat`/`_lng`, required on every device), in
	// degrees, the place the night check reads the sun from (BR-DEV-06(c)).
	Lat, Lng float64
	// NightExempt reports whether an accredited battery exempts the interval starting at `start` from the night check:
	// the reading's own device or one at its connection point, a storage device registered before the interval, not
	// deregistered, and accredited for the whole of it as BR-GC-04(c) resolves accreditation (BR-DEV-06(c); decision-log
	// E296). Nil exempts nothing. A registration alone never exempts: it is the registrant's act.
	NightExempt func(start time.Time, intervalMinutes int) bool
}

// JudgeQuality applies BR-DEV-06's computed checks to a submission and returns each reading's final verdict, in the
// order given: (a) the ceiling, then (c) the night check, then (b) the change check — the first that flags decides.
//
// ONLY AN `OK` READING IS JUDGED. The flag translation runs first (BR-DEV-06) and a reading it
// already landed ANOMALY or REJECTED keeps that verdict: the checks can only move OK → ANOMALY.
//
// THE READINGS ARE JUDGED IN TIME ORDER, and each verdict joins the history before the next
// reading is judged, so a submission spanning more than a day judges its later days against its
// earlier ones exactly as separate daily submissions would — a spike on day one does not enter
// day eight's baseline as OK.
//
// A READING THAT CANNOT BE JUDGED IS HELD. No policy version covering its hour, a version that
// does not state the parameters, or a device with no positive capacity: the reading lands
// ANOMALY, because OK means "passes both checks" (requirements §2.4) and a check that did not run was not
// passed. None of these is reachable through the documented surface — the seed covers every hour
// from go-live and `chk_dev_capacity` requires a positive capacity — so the hold is a backstop.
//
// THE VERSION STATES EVERY KEY OR JUDGES NOTHING (schemeparams.Quality; decision-log E296, refined 2026-11-21): (b) with
// its rank-th-highest baseline and its floor, and (c). A version missing a key — one cut before the floor and the night
// check existed would state none of them — is never judged by a weaker rule: its readings are held like those of a
// version that states no parameter at all.
//
// THE CHANGE CHECK'S SLOT IS THE READING'S OWN INTERVAL ON ITS DIRECTION'S CLOCK (SlotClock): the
// baseline is drawn from the `OK` readings of the same length that start at the same wall-clock
// time on each trailing day of that clock — the `rolling_baseline_rank`-th highest over the direction's lookback. At
// 15 minutes that is
// BR-DEV-06's slot-of-day; a 30- or 60-minute device is compared interval for interval with its own
// history (decision-log E44). On Africa/Cairo, the IMPORT clock, a fall-back day shows one hour of
// wall-clock times twice: both readings that share a time are judged against that slot, and both
// count in a later day's mean. A spring-forward day skips an hour, so that day holds no reading in
// those slots and adds nothing to their baseline (decision-log E49). The check is skipped until the
// device's first reading is at least `rolling_baseline_days` old on the same clock, and for a reading whose slot holds
// no `OK` reading in its last `rolling_baseline_days` — the re-arm window. So a sustained rise under the
// ceiling is held until that window holds only held readings, and is then accepted.
func JudgeQuality(in QualityInput) []string {
	// A reading is identified by its instant and length; its slot by its wall-clock start on the
	// direction's clock and its length. On UTC the two coincide; on Africa/Cairo a slot holds
	// two instants on a fall-back day and none on a spring-forward one.
	type key struct {
		t   int64
		len int
	}
	clock, clockOK := SlotClock(in.Direction)
	known := make(map[key]StoredReading, len(in.History)+len(in.Readings))
	slots := make(map[key][]key)
	remember := func(r StoredReading) {
		inst := key{r.T.UTC().Unix(), r.IntervalMinutes}
		if _, seen := known[inst]; !seen && clockOK {
			w := key{wallClock(r.T, clock).Unix(), r.IntervalMinutes}
			slots[w] = append(slots[w], inst)
		}
		known[inst] = r
	}
	for _, h := range in.History {
		remember(h)
	}

	order := make([]int, len(in.Readings))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return in.Readings[order[a]].T.Before(in.Readings[order[b]].T) })

	out := make([]string, len(in.Readings))
	for _, i := range order {
		r := in.Readings[i]
		r.IntervalMinutes = in.IntervalMinutes
		verdict := QualityAnomaly // a reading whose slot clock is unknown cannot be judged
		if clockOK {
			verdict = judgeOne(in, r, clock, func(wall time.Time) []StoredReading {
				var got []StoredReading
				for _, inst := range slots[key{wall.Unix(), in.IntervalMinutes}] {
					got = append(got, known[inst])
				}
				return got
			})
		} else if r.Quality != QualityOK {
			verdict = r.Quality
		}
		out[i] = verdict
		r.Quality = verdict
		remember(r)
	}
	return out
}

func judgeOne(in QualityInput, r StoredReading, clock *time.Location, slot func(wall time.Time) []StoredReading) string {
	if r.Quality != QualityOK {
		return r.Quality
	}
	p, ok := in.Policy(r.T.UTC().Truncate(time.Hour))
	if !ok || in.CapacityW == nil || *in.CapacityW <= 0 || p.Shape != CurrentQualityShape {
		return QualityAnomaly
	}
	// (a) the ceiling.
	if OverCeiling(r.Wh, *in.CapacityW, in.IntervalMinutes, p.CapacityTolerancePct) {
		return QualityAnomaly
	}
	// (c) the night check, SOLAR_PV only: physical, so it needs no history.
	exempt := in.NightExempt != nil && in.NightExempt(r.T, in.IntervalMinutes)
	if NightCheckApplies(p, in.Direction, in.Technology, exempt) &&
		OverNightTolerance(r.Wh, *in.CapacityW, in.IntervalMinutes, p.NightTolerancePermille) &&
		SunDownThroughout(r.T, in.IntervalMinutes, in.Lat, in.Lng) {
		return QualityAnomaly
	}
	// (b) the change check, for IMPORT and SOLAR_PV EXPORT only: any other EXPORT is judged by the ceiling alone.
	if !ChangeCheckApplies(in.Direction, in.Technology) {
		return QualityOK
	}
	// It is skipped until the device has that much history on the slot's clock.
	wall := wallClock(r.T, clock)
	days := int(p.RollingBaselineDays)
	if in.FirstReading.IsZero() || wallClock(in.FirstReading, clock).After(wall.AddDate(0, 0, -days)) {
		return QualityOK
	}
	okIn := func(from, to int) []int64 {
		var out []int64
		for k := from; k <= to; k++ {
			for _, h := range slot(wall.AddDate(0, 0, -k)) {
				if h.Quality == QualityOK {
					out = append(out, h.Wh)
				}
			}
		}
		return out
	}
	window := okIn(1, days) // the re-arm window: no OK reading there, nothing to exceed
	if len(window) == 0 {
		return QualityOK
	}
	// The lookback covers the re-arm window at least (schemeparams refuses a shorter one), so it holds an OK reading.
	look := okIn(1, max(int(p.LookbackDays(in.Direction)), days))
	sort.Slice(look, func(i, j int) bool { return look[i] > look[j] })
	rank := int(p.BaselineRank)
	if rank > len(look) {
		rank = len(look)
	}
	baseline := look[rank-1]
	if OverBaseline(r.Wh, baseline, 1, p.RollingDeviationPct) &&
		OverFloor(r.Wh, baseline, *in.CapacityW, in.IntervalMinutes, p.FloorPct) {
		return QualityAnomaly
	}
	return QualityOK
}

// PhotovoltaicTechnology is the one technology BR-DEV-06(c)'s night check applies to, and the one EXPORT technology its
// change check (b) judges: a photovoltaic device produces nothing while the sun is down, and its output follows the
// sun's clock (A1 `chk_dev_technology`; decision-log E320).
const PhotovoltaicTechnology = "SOLAR_PV"

// NightCheckApplies is the ONE statement of when BR-DEV-06(c) judges a reading, called by the ingest verdict (judgeOne)
// and the read's `held_because` (HeldBecause) so the two cannot drift: under a version of the change check's current
// shape, an EXPORT reading of a SOLAR_PV device that no accredited battery exempts (exempt, decision-log E296). It is a
// fixed rule of BR-DEV-06, not a rule-set key: `technology` is a closed domain, so no spelling nobody enumerated can
// choose it — the reason E49 gave against keying on `technology` no longer holds. A concentrating solar plant
// (SOLAR_CSP) is not night-checked: its thermal store can export after sunset.
func NightCheckApplies(p QualityParams, direction, technology string, exempt bool) bool {
	return p.Shape == CurrentQualityShape && direction == "EXPORT" && technology == PhotovoltaicTechnology && !exempt
}

// ChangeCheckApplies is the ONE statement of when BR-DEV-06(b) judges a reading, called by judgeOne and HeldBecause
// alike: every IMPORT reading, on the Africa/Cairo slot, and a SOLAR_PV EXPORT reading, on the UTC slot. An EXPORT
// reading of any other technology is judged by the ceiling alone (decision-log E320): wind, water and thermal plant
// follow no daily clock, and the slotless baseline measured for them held almost nothing in ordinary operation and
// held honest output for about a fortnight after every low spell.
func ChangeCheckApplies(direction, technology string) bool {
	return direction == "IMPORT" || (direction == "EXPORT" && technology == PhotovoltaicTechnology)
}

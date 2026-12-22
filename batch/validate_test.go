package batch

import (
	"errors"
	"testing"
	"time"
)

func TestValidate_AcceptsTheGoldenVector(t *testing.T) {
	// The vector is constructed so both identities hold on the same example: the register
	// span 10005400 − 10000000 = 5400 equals Σ readings[].wh, and three 60-minute readings
	// tile [00:00, 03:00) exactly.
	if err := Validate(goldenBatch(t)); err != nil {
		t.Fatalf("Validate rejected the published golden vector: %v", err)
	}
}

// A4 §5.3: "interval_minutes must divide 60 → otherwise 422 INTERVAL_INVALID. An interval
// that does not tile the hour can never complete one, so the readings would be accepted,
// anchored, and then silently never issue (BR-GC-04)."
func TestValidate_RejectsIntervalNotDividing60(t *testing.T) {
	for _, m := range []int{0, -15, 7, 45, 90} {
		b := goldenBatch(t)
		b.IntervalMinutes = m
		if err := Validate(b); !errors.Is(err, ErrIntervalInvalid) {
			t.Errorf("interval_minutes=%d: got %v, want ErrIntervalInvalid", m, err)
		}
	}
}

// A4 §5.3: period_start sits on the interval grid of its UTC hour. A batch shifted seven minutes
// tiles its own period perfectly and never tiles an hour — accepted, anchored, never issued.
func TestValidate_RejectsAPeriodOffTheIntervalGrid(t *testing.T) {
	b := shifted(goldenBatch(t), 7*time.Minute)
	if err := Validate(b); !errors.Is(err, ErrIntervalInvalid) {
		t.Fatalf("period_start %s: got %v, want ErrIntervalInvalid", b.PeriodStart, err)
	}
}

// A fractional instant is refused, never truncated (A2 §2): every instant at .5 s tiles its own
// period, and the canonical form would truncate the signed bytes back onto the grid.
func TestValidate_RejectsFractionalInstants(t *testing.T) {
	b := shifted(goldenBatch(t), 500*time.Millisecond)
	if err := Validate(b); !errors.Is(err, ErrIntervalInvalid) {
		t.Fatalf(".5 s instants: got %v, want ErrIntervalInvalid", err)
	}
}

// The grid is the INTERVAL's, not the hour's: a batch starting at :15 on a 15-minute grid is the
// backfill of an hour's missing intervals (BR-DEV-04), and it is accepted.
func TestValidate_AcceptsAMidHourStartOnTheIntervalGrid(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 15, 0, 0, time.UTC)
	b := Batch{OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: "EXPORT", IntervalMinutes: 15,
		PeriodStart: start, PeriodEnd: start.Add(30 * time.Minute), RegisterStartWh: 0, RegisterEndWh: 200, BatchSecret: testBatchSecret,
		Readings: []Reading{{T: start, Wh: 100, Flags: []string{}}, {T: start.Add(15 * time.Minute), Wh: 100, Flags: []string{}}}}
	if err := Validate(b); err != nil {
		t.Fatalf("a :15 start on the 15-minute grid: %v", err)
	}
}

// shifted moves every instant of b by d, so the batch still tiles its own period exactly.
func shifted(b Batch, d time.Duration) Batch {
	b.PeriodStart = b.PeriodStart.Add(d)
	b.PeriodEnd = b.PeriodEnd.Add(d)
	rs := make([]Reading, len(b.Readings))
	for i, r := range b.Readings {
		r.T = r.T.Add(d)
		rs[i] = r
	}
	b.Readings = rs
	return b
}

// A4 §5.3: the period is [period_start, period_end), so period_end must be strictly after
// period_start.
func TestValidate_RejectsNonPositivePeriod(t *testing.T) {
	b := goldenBatch(t)
	b.PeriodEnd = b.PeriodStart
	if err := Validate(b); !errors.Is(err, ErrIntervalInvalid) {
		t.Errorf("period_end == period_start: got %v, want ErrIntervalInvalid", err)
	}

	b = goldenBatch(t)
	b.PeriodEnd = b.PeriodStart.Add(-time.Hour)
	if err := Validate(b); !errors.Is(err, ErrIntervalInvalid) {
		t.Errorf("period_end before period_start: got %v, want ErrIntervalInvalid", err)
	}
}

// A4 §5.3: "record_count == (period_end − period_start) / interval_minutes — the period is
// [period_start, period_end), so the readings must tile it exactly."
func TestValidate_RejectsReadingsThatDoNotTileThePeriod(t *testing.T) {
	b := goldenBatch(t)
	b.Readings = b.Readings[:2] // two readings for a three-interval period
	if err := Validate(b); !errors.Is(err, ErrIntervalInvalid) {
		t.Errorf("under-filled period: got %v, want ErrIntervalInvalid", err)
	}
}

// A4 §5.3: "Σ readings[].wh == register_end_wh − register_start_wh ... otherwise 422
// REGISTER_MISMATCH, whole submission rejected (nothing partially stored)." ADR-014 puts
// both registers inside the signed payload so the operator attests to them.
func TestValidate_RejectsRegisterSpanMismatch(t *testing.T) {
	b := goldenBatch(t)
	b.RegisterEndWh = b.RegisterStartWh + 5399 // one Wh short of Σ readings
	if err := Validate(b); !errors.Is(err, ErrRegisterMismatch) {
		t.Errorf("register span mismatch: got %v, want ErrRegisterMismatch", err)
	}
}

// A4 §5.3: "and the registers are non-decreasing". A cumulative register that goes backwards
// is a meter roll-back, not a measurement.
func TestValidate_RejectsDecreasingRegisters(t *testing.T) {
	b := goldenBatch(t)
	b.RegisterStartWh = 10_005_400
	b.RegisterEndWh = 10_000_000
	if err := Validate(b); !errors.Is(err, ErrRegisterMismatch) {
		t.Errorf("decreasing registers: got %v, want ErrRegisterMismatch", err)
	}
}

// THE ORDER OF THE CHECKS IS LOAD-BEARING, and A4 §5.3 says why: the record-count identity
// "is the check that catches an end-instant written as the last interval's *start*, which
// would otherwise present as an unexplained REGISTER_MISMATCH."
//
// Here the operator made exactly that mistake: period_end is the last interval's start, and
// the register was read at that same wrong instant. BOTH identities now fail. The caller
// must be told the one that names their actual error.
func TestValidate_ReportsIntervalErrorBeforeRegisterError(t *testing.T) {
	b := goldenBatch(t)
	b.PeriodEnd = b.Readings[len(b.Readings)-1].T // 02:00Z — the last interval's START
	b.RegisterEndWh = b.RegisterStartWh + 1800 + 1900

	err := Validate(b)
	if !errors.Is(err, ErrIntervalInvalid) {
		t.Fatalf("got %v, want ErrIntervalInvalid — a REGISTER_MISMATCH here sends the "+
			"integrator hunting for a metering fault that does not exist", err)
	}
	if errors.Is(err, ErrRegisterMismatch) {
		t.Errorf("error reports both codes; the caller cannot tell which is their mistake: %v", err)
	}
}

// A4 §5.3 does not merely require the right NUMBER of readings: "the period is
// [period_start, period_end), so the readings must TILE it exactly". A count test passes every
// case below, which is the same trap BR-DEV-05 names for the issuance side — and here it is
// worse, because these readings would be stored and anchored before anything noticed.
func TestValidateRequiresTheReadingsToTileThePeriod(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	base := func(rs []Reading) Batch {
		var sum int64
		for _, r := range rs {
			sum += r.Wh
		}
		return Batch{
			OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: "EXPORT",
			IntervalMinutes: 15, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
			RegisterStartWh: 0, RegisterEndWh: sum, BatchSecret: testBatchSecret, Readings: rs,
		}
	}

	cases := []struct {
		name  string
		given []Reading
		want  error
	}{
		{"four intervals tiling the period", []Reading{
			{T: start, Wh: 100}, {T: start.Add(15 * time.Minute), Wh: 100},
			{T: start.Add(30 * time.Minute), Wh: 100}, {T: start.Add(45 * time.Minute), Wh: 100},
		}, nil},

		// The right count, all at one instant. Every arithmetic identity holds.
		{"four readings at the same instant are not a tiling", []Reading{
			{T: start, Wh: 100}, {T: start, Wh: 100}, {T: start, Wh: 100}, {T: start, Wh: 100},
		}, ErrIntervalInvalid},

		// The right count, one reading outside the period it claims to cover.
		{"a reading outside the period", []Reading{
			{T: start, Wh: 100}, {T: start.Add(15 * time.Minute), Wh: 100},
			{T: start.Add(30 * time.Minute), Wh: 100}, {T: start.Add(90 * time.Minute), Wh: 100},
		}, ErrIntervalInvalid},

		// The right count, one reading off the interval grid.
		{"a reading off the interval boundary", []Reading{
			{T: start, Wh: 100}, {T: start.Add(15 * time.Minute), Wh: 100},
			{T: start.Add(31 * time.Minute), Wh: 100}, {T: start.Add(45 * time.Minute), Wh: 100},
		}, ErrIntervalInvalid},

		// A2 §3.1 pins readings[] in reading_time ASC — "the two array orderings are part of
		// the rule rather than something the serializer decides". Out of order, the canonical
		// bytes differ from the ones a conforming operator would have signed.
		{"readings out of ascending order", []Reading{
			{T: start.Add(15 * time.Minute), Wh: 100}, {T: start, Wh: 100},
			{T: start.Add(30 * time.Minute), Wh: 100}, {T: start.Add(45 * time.Minute), Wh: 100},
		}, ErrIntervalInvalid},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Validate(base(c.given))
			if c.want == nil {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("Validate() = %v, want %v", err, c.want)
			}
		})
	}
}

// A4 §5.1 pins `wh` as ">= 0" and the column carries CHECK (energy_wh >= 0). Without a check
// here a negative reading reaches the INSERT and fails as a constraint violation — a 500 that
// tells the operator the server broke, when its submission was malformed.
func TestValidateRejectsANegativeReading(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	b := Batch{
		OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: "EXPORT",
		IntervalMinutes: 15, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
		RegisterStartWh: 0, RegisterEndWh: 200, BatchSecret: testBatchSecret,
		Readings: []Reading{
			{T: start, Wh: 300}, {T: start.Add(15 * time.Minute), Wh: -100},
			{T: start.Add(30 * time.Minute), Wh: 100}, {T: start.Add(45 * time.Minute), Wh: -100},
		},
	}
	if err := Validate(b); !errors.Is(err, ErrRegisterMismatch) && !errors.Is(err, ErrIntervalInvalid) {
		t.Fatalf("Validate() = %v, want a refusal for a negative reading", err)
	}
}

// `direction` is EXPORT | IMPORT and `chk_reading_dir` admits exactly those. Unvalidated, an
// unrecognised value was COERCED: the consent lookup mapped anything non-IMPORT to
// EXPORT_READINGS and the reading_id took the `EXP` segment, so a garbage direction was
// checked against the wrong grant and then failed at INSERT as a 500. A4 §1.1 states the rule
// generally — "a literal in a documented body must be one the column's own CHECK admits" —
// and names the failure it guards: a plausible near-synonym from a neighbouring domain.
func TestValidateRejectsAnUnrecognisedDirection(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	for _, dir := range []string{"", "export", "NET", "BIDIRECTIONAL", "EXPORT_READINGS"} {
		t.Run(dir, func(t *testing.T) {
			b := Batch{
				OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: dir,
				IntervalMinutes: 15, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
				RegisterStartWh: 0, RegisterEndWh: 400, BatchSecret: testBatchSecret,
				Readings: []Reading{
					{T: start, Wh: 100}, {T: start.Add(15 * time.Minute), Wh: 100},
					{T: start.Add(30 * time.Minute), Wh: 100}, {T: start.Add(45 * time.Minute), Wh: 100},
				},
			}
			if err := Validate(b); !errors.Is(err, ErrMalformedPayload) {
				t.Fatalf("Validate(direction=%q) = %v, want ErrMalformedPayload", dir, err)
			}
		})
	}
}

// BIDIRECTIONAL is the sharpest case and gets its own note: it is a legitimate value of
// `devices.direction` (what the device METERS) and is NOT a value of a reading's direction
// (what this batch CARRIES). Borrowing it here is exactly the neighbouring-domain synonym
// A4 §1.1 warns survives review longest.
func TestValidateAcceptsOnlyTheTwoReadingDirections(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	for _, dir := range []string{"EXPORT", "IMPORT"} {
		b := Batch{
			OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: dir,
			IntervalMinutes: 15, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
			RegisterStartWh: 0, RegisterEndWh: 400, BatchSecret: testBatchSecret,
			Readings: []Reading{
				{T: start, Wh: 100}, {T: start.Add(15 * time.Minute), Wh: 100},
				{T: start.Add(30 * time.Minute), Wh: 100}, {T: start.Add(45 * time.Minute), Wh: 100},
			},
		}
		if err := Validate(b); err != nil {
			t.Errorf("Validate(direction=%q) = %v, want nil", dir, err)
		}
	}
}

// A4 §5.1 documents the flag domain as TAMPER_EVENT | CLOCK_DRIFT | ESTIMATED, but
// `meter_readings.quality_flags` is an unconstrained TEXT[] — there is no CHECK to refuse a
// value outside it. That matters more than an ordinary typo: `ESTIMATED` is what BLOCKS
// issuance (A3 §3.1), so a misspelled flag is stored, is anchored inside the operator-signed
// payload, and then fails to block anything — the registry certifies estimated data while the
// operator's own record says it was flagged. The door refuses what the column cannot.
func TestValidateRejectsAnUnrecognisedQualityFlag(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	mk := func(flags []string) Batch {
		return Batch{
			OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: "EXPORT",
			IntervalMinutes: 15, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
			RegisterStartWh: 0, RegisterEndWh: 400, BatchSecret: testBatchSecret,
			Readings: []Reading{
				{T: start, Wh: 100, Flags: flags},
				{T: start.Add(15 * time.Minute), Wh: 100},
				{T: start.Add(30 * time.Minute), Wh: 100},
				{T: start.Add(45 * time.Minute), Wh: 100},
			},
		}
	}

	for _, ok := range [][]string{nil, {}, {"ESTIMATED"}, {"TAMPER_EVENT", "CLOCK_DRIFT"},
		{"CLOCK_DRIFT", "ESTIMATED", "TAMPER_EVENT"}} {
		if err := Validate(mk(ok)); err != nil {
			t.Errorf("Validate(flags=%v) = %v, want nil", ok, err)
		}
	}

	// `ESTIMATE` and `Estimated` are the two that would actually be typed.
	for _, bad := range [][]string{{"ESTIMATE"}, {"Estimated"}, {"estimated"}, {"TAMPER"},
		{"ESTIMATED", "REJECTED"}} {
		if err := Validate(mk(bad)); !errors.Is(err, ErrMalformedPayload) {
			t.Errorf("Validate(flags=%v) = %v, want ErrMalformedPayload", bad, err)
		}
	}
}

// A duplicate flag is not a second declaration of anything, and it changes the canonical bytes
// (A2 §3.1 sorts the array but does not dedupe), so two operators declaring the same thing
// would produce different hashes.
func TestValidateRejectsADuplicateQualityFlag(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	b := Batch{
		OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: "EXPORT",
		IntervalMinutes: 15, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
		RegisterStartWh: 0, RegisterEndWh: 400, BatchSecret: testBatchSecret,
		Readings: []Reading{
			{T: start, Wh: 100, Flags: []string{"ESTIMATED", "ESTIMATED"}},
			{T: start.Add(15 * time.Minute), Wh: 100},
			{T: start.Add(30 * time.Minute), Wh: 100},
			{T: start.Add(45 * time.Minute), Wh: 100},
		},
	}
	if err := Validate(b); !errors.Is(err, ErrMalformedPayload) {
		t.Fatalf("Validate() = %v, want ErrMalformedPayload for a duplicated flag", err)
	}
}

// A2 §2's integer bound at the door (A4 §5.3): a reading implying 10^12 Wh or more in an hour is outside
// the documented domain, MALFORMED_PAYLOAD, whole. The limit is exact at every interval length — one Wh
// below it is admitted — so one interval length per hour keeps every hour's sum below 10^12.
func TestValidateRefusesAReadingAtTheRateBound(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	batch := func(minutes int, wh int64) Batch {
		return Batch{
			OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: "EXPORT",
			IntervalMinutes: minutes, PeriodStart: start, PeriodEnd: start.Add(time.Duration(minutes) * time.Minute),
			RegisterStartWh: 0, RegisterEndWh: wh, BatchSecret: testBatchSecret,
			Readings: []Reading{{T: start, Wh: wh}},
		}
	}
	for _, c := range []struct {
		minutes int
		limit   int64 // ⌈10^12 × minutes / 60⌉, the first refused value
	}{
		{60, 1_000_000_000_000}, {15, 250_000_000_000}, {5, 83_333_333_334}, {1, 16_666_666_667},
	} {
		if err := Validate(batch(c.minutes, c.limit)); !errors.Is(err, ErrMalformedPayload) {
			t.Errorf("%d-minute reading of %d Wh: Validate() = %v, want MALFORMED_PAYLOAD", c.minutes, c.limit, err)
		}
		if err := Validate(batch(c.minutes, c.limit-1)); err != nil {
			t.Errorf("%d-minute reading of %d Wh refused: %v", c.minutes, c.limit-1, err)
		}
		// Twelve readings, or four, or sixty, of the largest admitted value still sum below 10^12.
		if sum := (c.limit - 1) * int64(60/c.minutes); sum >= 1_000_000_000_000 {
			t.Errorf("%d-minute hour sums to %d at the bound", c.minutes, sum)
		}
	}
}

// A4 §5.3 (3) evaluates "interval length, grid, tiling, registers" in one order, and the first refusal
// answers. The tiling walk therefore finishes before any reading's value is judged: a submission that
// fails to tile answers INTERVAL_INVALID whichever reading carries a bad value, rather than the answer
// depending on which fault comes first in the array.
func TestValidateFinishesTheTilingWalkBeforeJudgingAnyReadingsValue(t *testing.T) {
	start := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	base := func() Batch {
		return Batch{OperatorID: "OP-EG-0007", DeviceID: "EG-0001-F01-M01", Direction: "EXPORT",
			IntervalMinutes: 15, PeriodStart: start, PeriodEnd: start.Add(time.Hour),
			RegisterStartWh: 0, RegisterEndWh: 400, BatchSecret: testBatchSecret,
			Readings: []Reading{
				{T: start, Wh: 100, Flags: []string{}},
				{T: start.Add(15 * time.Minute), Wh: 100, Flags: []string{}},
				{T: start.Add(30 * time.Minute), Wh: 100, Flags: []string{}},
				{T: start.Add(50 * time.Minute), Wh: 100, Flags: []string{}}, // off the tile
			}}
	}
	for name, spoil := range map[string]func(*Reading){
		"a negative delta":       func(r *Reading) { r.Wh = -1 },
		"an unknown flag":        func(r *Reading) { r.Flags = []string{"GUESSED"} },
		"a repeated flag":        func(r *Reading) { r.Flags = []string{"ESTIMATED", "ESTIMATED"} },
		"a reading at the bound": func(r *Reading) { r.Wh = 1 << 50 },
	} {
		b := base()
		spoil(&b.Readings[0])
		if err := Validate(b); !errors.Is(err, ErrIntervalInvalid) {
			t.Errorf("%s on reading 0, reading 3 off the tile: err = %v, want ErrIntervalInvalid", name, err)
		}
	}
}

// A2 §2: every integer the canonical bytes carry is inside ±(2^53 − 1), I-JSON's range, and the ceiling
// is reached only by refusal. The registers are the one integer of the signed submission no other door
// rule bounds — each `wh` is held under the rate bound, and the count by the period — so the door refuses
// a register past the range as 400 MALFORMED_PAYLOAD rather than letting the signature check fail on
// bytes the canonicalizer will not produce. Tested at both edges, on both registers.
func TestValidateBoundsTheRegistersAtTheCanonicalIntegerRange(t *testing.T) {
	const max = int64(1<<53 - 1)
	span := int64(5400) // the golden vector's Σ readings[].wh
	ok := goldenBatch(t)
	ok.RegisterEndWh, ok.RegisterStartWh = max, max-span
	if err := Validate(ok); err != nil {
		t.Fatalf("register_end_wh at 2^53 − 1: %v, want accepted", err)
	}
	neg := goldenBatch(t)
	neg.RegisterStartWh, neg.RegisterEndWh = -max, -max+span
	if err := Validate(neg); err != nil {
		t.Fatalf("register_start_wh at −(2^53 − 1): %v, want accepted", err)
	}
	over := goldenBatch(t)
	over.RegisterEndWh, over.RegisterStartWh = max+1, max+1-span
	if err := Validate(over); !errors.Is(err, ErrMalformedPayload) {
		t.Fatalf("register_end_wh at 2^53: %v, want ErrMalformedPayload", err)
	}
	under := goldenBatch(t)
	under.RegisterStartWh, under.RegisterEndWh = -max-1, -max-1+span
	if err := Validate(under); !errors.Is(err, ErrMalformedPayload) {
		t.Fatalf("register_start_wh at −2^53: %v, want ErrMalformedPayload", err)
	}
}

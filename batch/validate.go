package batch

import (
	"errors"
	"fmt"
	"time"

	"github.com/CarboniBank/green-verifier/canonical"
	"github.com/CarboniBank/green-verifier/head"
)

// The ingest refusals of A4 §5.3 that a submission can fail on its own contents, without
// consulting anything. They are sentinels so a caller can map them to the wire codes and
// HTTP statuses A4 publishes, without parsing a message.
//
// The other refusals in A4 §5.3 — CONSENT_MISSING, BATCH_SIGNATURE_INVALID,
// DEVICE_NOT_ACCREDITED, PERMISSION_DENIED — are not here: each needs a stored grant, key,
// accreditation act or certificate identity to decide, so they belong with the code that
// reaches those, not with the arithmetic.
var (
	// ErrIntervalInvalid maps to 422 INTERVAL_INVALID.
	ErrIntervalInvalid = errors.New("INTERVAL_INVALID")
	// ErrRegisterMismatch maps to 422 REGISTER_MISMATCH.
	ErrRegisterMismatch = errors.New("REGISTER_MISMATCH")
	// ErrMalformedPayload maps to 400 MALFORMED_PAYLOAD: a body that cannot be the canonical document the operator
	// signed — unparseable JSON, a member outside the body's set, or a literal outside its member's domain.
	ErrMalformedPayload = errors.New("MALFORMED_PAYLOAD")
)

// IntegerBound is the bound on every integer an anchored message carries whose type alone would allow more: strictly
// below 10^12, so at most twelve digits. A reading implying that much energy in an hour is a 1 TW device.
const IntegerBound int64 = 1_000_000_000_000

// Validate applies the identities A4 §5.3 enforces over a submission's own contents.
//
// A failure rejects the WHOLE submission — A4 §5.3 is explicit that nothing is partially
// stored — so this returns on the first failure rather than collecting.
//
// THE ORDER OF THE CHECKS IS PART OF THE SPECIFICATION, not an implementation detail. A4
// §5.3 states that the record-count identity "is the check that catches an end-instant
// written as the last interval's start, which would otherwise present as an unexplained
// REGISTER_MISMATCH". Writing period_end as the last interval's start fails BOTH identities:
// the readings no longer tile the period, and the register span is one interval short. Only
// one of those two errors names what the operator actually did, so the interval checks run
// first and this function returns before the register checks can mislabel it.
func Validate(b Batch) error {
	// The direction domain, checked rather than coerced. `chk_reading_dir` admits EXPORT and
	// IMPORT and nothing else; BIDIRECTIONAL is a `devices.direction` value — what the device
	// METERS — and is not a value a reading carries. Unchecked, an unrecognised value fell
	// through to the EXPORT branch of both the consent-scope and reading_id derivations, so it
	// was tested against the wrong grant and then refused by the database as a server error.
	if b.Direction != "EXPORT" && b.Direction != "IMPORT" {
		return fmt.Errorf("%w: direction %q is not EXPORT or IMPORT", ErrMalformedPayload, b.Direction)
	}

	// A4 §5.3: an interval that does not tile the hour can never complete one, so its
	// readings would be accepted, anchored, and then silently never issue (BR-GC-04).
	if b.IntervalMinutes <= 0 || 60%b.IntervalMinutes != 0 {
		return fmt.Errorf("%w: interval_minutes=%d does not divide 60",
			ErrIntervalInvalid, b.IntervalMinutes)
	}

	// A4 §5.3: period_start sits on the interval grid — whole seconds, and its epoch a multiple of
	// interval_minutes × 60. interval_minutes divides 60, so that is minute ≡ 0 (mod interval) inside
	// the UTC hour; the walk below then puts every reading and period_end on the grid too. An
	// interval off the grid is accepted, anchored, and never tiles an hour, so it never issues; and
	// its corrected resubmission lands as extra rows beside it, poisoning the hour for good.
	//
	// A FRACTIONAL INSTANT IS REFUSED, NEVER TRUNCATED (A2 §2: the stored instant is the canonical
	// instant; truncate where the registry makes the signed bytes, refuse where a third party signed
	// them). The operator signed these bytes, and truncating would store an instant the body did not
	// carry. The grid test refuses it with no branch of its own: a fraction is off every grid.
	if !onGrid(b.PeriodStart, b.IntervalMinutes) {
		return fmt.Errorf("%w: period_start %s is not on the %d-minute grid of its UTC hour "+
			"(whole seconds, epoch a multiple of %d s)", ErrIntervalInvalid,
			b.PeriodStart.UTC().Format(time.RFC3339Nano), b.IntervalMinutes, b.IntervalMinutes*60)
	}

	// The period is [period_start, period_end) — start inclusive, end exclusive (A2 §3.1).
	span := b.PeriodEnd.Sub(b.PeriodStart)
	if span <= 0 {
		return fmt.Errorf("%w: period_end (%s) is not after period_start (%s)",
			ErrIntervalInvalid, Instant(b.PeriodEnd), Instant(b.PeriodStart))
	}

	// record_count == (period_end − period_start) / interval_minutes. The readings must tile
	// the period exactly: a period that is not a whole number of intervals cannot be tiled by
	// any number of them.
	interval := time.Duration(b.IntervalMinutes) * time.Minute
	if span%interval != 0 {
		return fmt.Errorf("%w: period [%s, %s) is %v, not a whole number of %d-minute intervals",
			ErrIntervalInvalid, Instant(b.PeriodStart), Instant(b.PeriodEnd),
			span, b.IntervalMinutes)
	}
	if want := int(span / interval); len(b.Readings) != want {
		return fmt.Errorf("%w: %d reading(s) for a period of %d interval(s) of %d minutes",
			ErrIntervalInvalid, len(b.Readings), want, b.IntervalMinutes)
	}

	// THE READINGS MUST TILE THE PERIOD, AND COUNTING THEM IS NOT THAT. A4 §5.3: "the period
	// is [period_start, period_end), so the readings must tile it exactly". The count identity
	// above passes four readings at one instant, a reading outside the period, and a reading
	// off the interval grid — each of which would be stored and ANCHORED before anything
	// noticed. It is the same trap BR-DEV-05 names on the issuance side, one door earlier.
	//
	// One walk decides five things, which is why they are not five branches: strict ascending
	// order (A2 §3.1 pins `readings[]` in reading_time ASC, and JCS does not reorder arrays, so
	// the order is part of the canonical bytes), no duplicate interval, no gap, no reading
	// outside the period, and every reading on an interval boundary. Each is the same
	// comparison at a different point.
	//
	// THE WALK FINISHES BEFORE ANY READING'S VALUE IS JUDGED. A4 §5.3 (3) is "interval length, grid,
	// tiling, registers", first refusal answering; interleaving the value checks with the walk made
	// the answer depend on which fault came first in the array.
	cursor := b.PeriodStart
	for _, r := range b.Readings {
		if !r.T.Equal(cursor) {
			return fmt.Errorf("%w: expected an interval starting %s, got %s — the readings must "+
				"tile [%s, %s) in ascending order",
				ErrIntervalInvalid, Instant(cursor), Instant(r.T),
				Instant(b.PeriodStart), Instant(b.PeriodEnd))
		}
		cursor = cursor.Add(interval)
	}
	if !cursor.Equal(b.PeriodEnd) {
		return fmt.Errorf("%w: the readings cover [%s, %s), not the declared period ending %s",
			ErrIntervalInvalid, Instant(b.PeriodStart), Instant(cursor),
			Instant(b.PeriodEnd))
	}

	// Each reading's own value, in reading order: its flags, its sign, its rate.
	// energy_wh × 60 / interval_minutes ≥ 10^12 ⇔ energy_wh ≥ ⌈10^12 × interval_minutes / 60⌉, in integers.
	rateLimit := (IntegerBound*int64(b.IntervalMinutes) + 59) / 60
	for _, r := range b.Readings {
		if err := validateFlags(r); err != nil {
			return err
		}
		// `wh` is a DELTA and A4 §5.1 pins it >= 0; a negative one is the register decreasing
		// across that interval, which is the case REGISTER_MISMATCH already names ("the registers
		// are non-decreasing"). Without this the value reaches the INSERT and fails
		// `CHECK (energy_wh >= 0)` as a 500 — telling the operator the server broke when its
		// submission was malformed.
		if r.Wh < 0 {
			return fmt.Errorf("%w: interval %s carries %d Wh; a delta is never negative",
				ErrRegisterMismatch, Instant(r.T), r.Wh)
		}
		// A2 §2's integer bound, at the door (A4 §5.3, A1 `chk_reading_rate_bound`): a reading implying
		// 10^12 Wh or more in an hour — a 1 TW device — is outside the documented domain. With one interval
		// length per hour (A4 §5.3) no hour then sums to 10^12, so `chk_gc_serial_bound` is reached only by
		// this refusal and never by an aborted issuance insert (A2 §4.2.1).
		if r.Wh >= rateLimit {
			return fmt.Errorf("%w: interval %s carries %d Wh in %d minutes, at or above %d Wh per hour",
				ErrMalformedPayload, Instant(r.T), r.Wh, b.IntervalMinutes, IntegerBound)
		}
	}

	// A2 §2: every integer the canonical bytes carry is inside ±(2^53 − 1), I-JSON's range, and the
	// ceiling is reached only by refusal. The registers are the one integer here no other rule bounds —
	// each `wh` sits under the rate bound above — so a register past the range is a literal outside the
	// documented domain, refused before the signature check meets bytes the canonicalizer will not emit.
	for _, reg := range []struct {
		member string
		v      int64
	}{{"register_start_wh", b.RegisterStartWh}, {"register_end_wh", b.RegisterEndWh}} {
		if reg.v > canonical.MaxSafeInteger || reg.v < -canonical.MaxSafeInteger {
			return fmt.Errorf("%w: %s %d is outside ±(2^53 − 1), the canonical integer range (A2 §2)",
				ErrMalformedPayload, reg.member, reg.v)
		}
	}

	// ADR-014: the operator sends interval deltas AND the cumulative register at each end of
	// the period, both inside the signed payload, so the operator attests to both and the
	// registers are bound by readings_hash, which the signed head carries, with no extra on-chain bytes.
	if b.RegisterEndWh < b.RegisterStartWh {
		return fmt.Errorf("%w: register_end_wh (%d) is below register_start_wh (%d)",
			ErrRegisterMismatch, b.RegisterEndWh, b.RegisterStartWh)
	}

	var sum int64
	for _, r := range b.Readings {
		sum += r.Wh
	}
	if span := b.RegisterEndWh - b.RegisterStartWh; sum != span {
		return fmt.Errorf("%w: Σ readings[].wh = %d, register span = %d",
			ErrRegisterMismatch, sum, span)
	}

	// The batch secret every hour's salt is derived from (A2 §3.1): 32 bytes in its one spelling, or the body is
	// not the document the operator signed. Judged last, after the arithmetic A4 §5.3 orders first.
	if err := head.CheckSecret(b.BatchSecret); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedPayload, err)
	}
	return nil
}

// onGrid reports whether t is an interval boundary: no sub-second part, and its Unix epoch a
// multiple of interval_minutes × 60. Epoch arithmetic, never a zone-dependent truncation — the same
// form `chk_ingest_grid` and `chk_reading_grid` state in A1.
func onGrid(t time.Time, intervalMinutes int) bool {
	if intervalMinutes <= 0 || t.Nanosecond() != 0 {
		return false
	}
	step := int64(intervalMinutes) * 60
	sec := t.Unix()
	return ((sec%step)+step)%step == 0
}

// qualityFlags is the operator-side flag domain of A4 §5.1: TAMPER_EVENT | CLOCK_DRIFT |
// ESTIMATED. It is Carboni's `quality_status` vocabulary's sibling and NOT the same set —
// OK/ANOMALY/REJECTED is the platform's verdict, computed after ingest, and an operator cannot
// attest to a judgment made about it (A2 §3.1).
var qualityFlags = map[string]bool{"TAMPER_EVENT": true, "CLOCK_DRIFT": true, "ESTIMATED": true}

// IsQualityFlag reports whether f is one of the operator's quality flags (A2 §3.1, A4 §5.1): what a gateway holds a
// source's flags to before it signs them, so it never signs a batch the door is certain to refuse for one.
func IsQualityFlag(f string) bool { return qualityFlags[f] }

// validateFlags is the ingest door's refusal of a flag outside the operator domain, in front of
// the database's own `chk_reading_flags` (A1 meter_readings). It refuses at the door, with the
// reading named, rather than letting the batch reach the CHECK and fail as an internal error.
// The domain decides whether a reading issues: `ESTIMATED` lands the reading REJECTED
// (BR-DEV-06), and BR-GC-04(b) then refuses its hour; a misspelling that got through would be
// signed and anchored while blocking nothing.
func validateFlags(r Reading) error {
	seen := make(map[string]bool, len(r.Flags))
	for _, f := range r.Flags {
		if !qualityFlags[f] {
			return fmt.Errorf("%w: %s carries quality flag %q, which is not one of "+
				"TAMPER_EVENT, CLOCK_DRIFT, ESTIMATED",
				ErrMalformedPayload, Instant(r.T), f)
		}
		// A2 §3.1: each flag at most once. A repeated flag changes the canonical bytes without
		// changing what is declared — two operators saying the same thing would produce different
		// hashes and different signatures — and deduplicating would verify bytes nobody sent.
		if seen[f] {
			return fmt.Errorf("%w: %s repeats quality flag %q",
				ErrMalformedPayload, Instant(r.T), f)
		}
		seen[f] = true
	}
	return nil
}

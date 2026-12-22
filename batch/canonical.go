// Package measure implements meter-data ingest: the canonical form of an operator's
// submission, its hash, and the checks that submission must pass.
package batch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CarboniBank/green-verifier/canonical"
)

// Reading is one metering interval of a submission.
//
// Flags is the operator's DECLARATION about the interval (A2 §3.1) — it is inside the
// signed bytes deliberately, so that ESTIMATED and TAMPER_EVENT are operator-attested and
// not merely operator-asserted. Carboni's own verdict about a reading is computed after
// ingest and is NOT part of this document: an operator cannot attest to a judgment made
// about it.
type Reading struct {
	T     time.Time
	Wh    int64
	Flags []string
}

// Batch is one operator submission: one device, one direction, one period.
//
// The period is [PeriodStart, PeriodEnd) — start inclusive, end exclusive (A2 §3.1).
// PeriodEnd is the instant AFTER the last interval, and RegisterEndWh is the cumulative
// register read at that instant.
type Batch struct {
	OperatorID      string
	DeviceID        string
	Direction       string
	IntervalMinutes int
	PeriodStart     time.Time
	PeriodEnd       time.Time
	RegisterStartWh int64
	RegisterEndWh   int64
	// BatchSecret is the batch's 32-byte secret, 64 lower-case hex digits (A2 §3.1): every hour's salt is derived
	// from it, and it travels only inside the readings document, which readings_hash binds and nothing publishes.
	BatchSecret string
	Readings    []Reading
}

// ReadingsDocument returns the canonical bytes of the submission's readings document, as defined by
// A2 §3.1 — which is their single definition.
//
// These are the bytes `readings_hash` is taken over, which the operator's signed head carries
// (A2 §3.1), and the bytes a third-party operator must reproduce exactly. They are NOT the REST
// wire bytes: the request body is a superset carrying the head and two unsigned members (A4 §5.1),
// so the door rebuilds these bytes from the decoded Batch and holds the head's readings_hash to them.
//
// The rule is JCS (RFC 8785), which fixes object key order, number format, string escaping
// and whitespace to the byte. This emitter writes the fixed A2 §3.1 shape directly in JCS
// key order rather than canonicalizing an arbitrary value tree: the shape is closed, so a
// general canonicalizer would add reachable code paths this payload can never take. Four
// other documents in the design publish JCS vectors (A2 §3.6, A3 §6.1, A2 §11.3); when the
// second of them is built, the common parts belong in one place rather than two.
//
// JCS does not reorder arrays, so the two array orderings are part of the rule rather than
// something the serializer decides: Readings stays in the caller's order, which the caller
// supplies in reading_time ASC, and each reading's Flags is sorted ascending here.
func ReadingsDocument(b Batch) ([]byte, error) {
	var sb strings.Builder

	// Top-level members, in JCS order (keys sorted as UTF-16 code units; these are ASCII,
	// so that is plain lexicographic order): batch_secret, device_id, direction, interval_minutes,
	// operator_id, period_end, period_start, readings, register_end_wh, register_start_wh.
	sb.WriteByte('{')
	if err := writeString(&sb, "batch_secret", b.BatchSecret); err != nil {
		return nil, err
	}
	sb.WriteByte(',')
	return readingsBody(&sb, b)
}

// retryDocument is the readings document without its batch_secret member: the bytes RetryHash is taken over. The two
// share every member after the secret, written by readingsBody.
func retryDocument(b Batch) ([]byte, error) {
	var sb strings.Builder
	sb.WriteByte('{')
	return readingsBody(&sb, b)
}

// readingsBody writes the readings document's members after batch_secret, in JCS order, and closes the object.
func readingsBody(sb *strings.Builder, b Batch) ([]byte, error) {

	if err := writeString(sb, "device_id", b.DeviceID); err != nil {
		return nil, err
	}
	sb.WriteByte(',')
	if err := writeString(sb, "direction", b.Direction); err != nil {
		return nil, err
	}
	sb.WriteByte(',')
	if err := writeInt(sb, "interval_minutes", int64(b.IntervalMinutes)); err != nil {
		return nil, err
	}
	sb.WriteByte(',')
	if err := writeString(sb, "operator_id", b.OperatorID); err != nil {
		return nil, err
	}
	sb.WriteByte(',')
	writeRaw(sb, "period_end", quote(Instant(b.PeriodEnd)))
	sb.WriteByte(',')
	writeRaw(sb, "period_start", quote(Instant(b.PeriodStart)))
	sb.WriteByte(',')

	sb.WriteString(`"readings":[`)
	for i, r := range b.Readings {
		if i > 0 {
			sb.WriteByte(',')
		}
		// Reading members in JCS order: flags, t, wh.
		sb.WriteString(`{"flags":[`)
		// A2 §3.1 pins this ordering because JCS does not reorder arrays: two operators
		// sending the same flags in different orders must produce the same bytes. Sorting a
		// copy keeps the caller's slice untouched — a canonicalizer that mutates its input
		// is a canonicalizer that changes what the caller then stores.
		flags := append([]string(nil), r.Flags...)
		sort.Strings(flags)
		for j, f := range flags {
			if j > 0 {
				sb.WriteByte(',')
			}
			s, err := jsonString(f)
			if err != nil {
				return nil, fmt.Errorf("readings[%d].flags[%d]: %w", i, j, err)
			}
			sb.WriteString(s)
		}
		sb.WriteString(`],`)
		writeRaw(sb, "t", quote(Instant(r.T)))
		sb.WriteByte(',')
		if err := writeInt(sb, "wh", r.Wh); err != nil {
			return nil, fmt.Errorf("readings[%d]: %w", i, err)
		}
		sb.WriteByte('}')
	}
	sb.WriteString(`],`)

	if err := writeInt(sb, "register_end_wh", b.RegisterEndWh); err != nil {
		return nil, err
	}
	sb.WriteByte(',')
	if err := writeInt(sb, "register_start_wh", b.RegisterStartWh); err != nil {
		return nil, err
	}

	sb.WriteByte('}')
	return []byte(sb.String()), nil
}

// ReadingsHash returns readings_hash for the submission: SHA-256 over the readings document's
// canonical bytes, rendered with the sha256: prefix and lower-case hex that ADR-009 pins for every
// hash-valued value in this design.
func ReadingsHash(b Batch) (string, error) {
	payload, err := ReadingsDocument(b)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// Instant renders t in the canonical instant form of A2 §2:
// YYYY-MM-DDTHH:MM:SSZ, exactly second precision, no fractional part at all, UTC only,
// literal trailing Z — never +00:00 and never a lower-case z.
//
// This is a canonicalization rule, not a display preference. JCS canonicalizes JSON
// structure and does not reach inside a string, so 10:00:00Z and 10:00:00.000Z are the same
// instant and two different documents with two different hashes. Postgres holds TIMESTAMPTZ
// at microsecond precision and Go's time.Time at nanosecond, so a value serialized from
// memory and the same value after a database round-trip disagree unless the form is pinned.
//
// Truncation is toward negative infinity, never rounding: rounding could move an instant
// across an hour boundary and so change the production_hour a certificate claims.
//
// At the meter door the truncation never bites: a submission's instants were signed by the
// operator, so a fractional one is refused by Validate rather than truncated here (A2 §2 — the
// stored instant is the canonical instant).
func Instant(t time.Time) string {
	u := t.UTC()
	// The layout is built without a trailing "Z" token: in a Go layout "Z" introduces a
	// zone specifier, so writing the literal separately is what guarantees the literal.
	return u.Format("2006-01-02T15:04:05") + "Z"
}

func writeRaw(sb *strings.Builder, key, rawValue string) {
	sb.WriteString(quote(key))
	sb.WriteByte(':')
	sb.WriteString(rawValue)
}

// writeInt emits an integer verbatim, which is RFC 8785's form only inside ±(2^53 − 1); outside it the
// integer is refused, as canonical.Marshal refuses it (A2 §2), so the two emitters stay one rule.
func writeInt(sb *strings.Builder, key string, v int64) error {
	if v > canonical.MaxSafeInteger || v < -canonical.MaxSafeInteger {
		return fmt.Errorf("%s: %d is outside ±(2^53 − 1), the I-JSON range JCS reproduces exactly", key, v)
	}
	writeRaw(sb, key, strconv.FormatInt(v, 10))
	return nil
}

func writeString(sb *strings.Builder, key, v string) error {
	s, err := jsonString(v)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	writeRaw(sb, key, s)
	return nil
}

func quote(s string) string { return `"` + s + `"` }

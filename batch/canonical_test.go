package batch

import (
	"strings"
	"testing"
	"time"
)

// The golden vector published in A2 §3.1.
//
// A2 §3.1 is the single definition of these bytes: they are the readings document the operator's head binds, what
// readings_hash is taken over, and what a third-party operator must reproduce
// byte for byte. The section states why it is published at all — "a mismatch here means
// every signature they ever send is invalid, and the failure surfaces as
// BATCH_SIGNATURE_INVALID with no clue as to which of the six canonicalization rules was
// missed."
//
// This fixture is a transcription of the specification. TestTheVectorFileIsTheGoldenVector holds
// it to fixtures/vectors/readings.json, and the registry's own tests hold that file to the text
// A2 §3.1 publishes, so a specification edit that moves the vector fails a build.
const (
	goldenCanonical = `{"batch_secret":"000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f","device_id":"EG-0001-F01-M01","direction":"EXPORT","interval_minutes":60,` +
		`"operator_id":"OP-EG-0007","period_end":"2026-07-01T03:00:00Z",` +
		`"period_start":"2026-07-01T00:00:00Z","readings":[` +
		`{"flags":[],"t":"2026-07-01T00:00:00Z","wh":1800},` +
		`{"flags":[],"t":"2026-07-01T01:00:00Z","wh":1900},` +
		`{"flags":["ESTIMATED"],"t":"2026-07-01T02:00:00Z","wh":1700}],` +
		`"register_end_wh":10005400,"register_start_wh":10000000}`

	goldenBytes = 487
	goldenHash  = "sha256:0bb8d65a86f156a93f6d28acf630a6fbbedd51431808684130b9b81be97060d4"
)

func ts(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("bad fixture timestamp %q: %v", s, err)
	}
	return v.UTC()
}

// goldenBatch is the vector's input document, as A2 §3.1 prints it.
func goldenBatch(t *testing.T) Batch {
	t.Helper()
	return Batch{
		OperatorID:      "OP-EG-0007",
		DeviceID:        "EG-0001-F01-M01",
		Direction:       "EXPORT",
		IntervalMinutes: 60,
		PeriodStart:     ts(t, "2026-07-01T00:00:00Z"),
		PeriodEnd:       ts(t, "2026-07-01T03:00:00Z"),
		RegisterStartWh: 10_000_000,
		RegisterEndWh:   10_005_400, BatchSecret: testBatchSecret,
		Readings: []Reading{
			{T: ts(t, "2026-07-01T00:00:00Z"), Wh: 1800, Flags: []string{}},
			{T: ts(t, "2026-07-01T01:00:00Z"), Wh: 1900, Flags: []string{}},
			{T: ts(t, "2026-07-01T02:00:00Z"), Wh: 1700, Flags: []string{"ESTIMATED"}},
		},
	}
}

func TestReadingsDocument_ReproducesGoldenVector(t *testing.T) {
	got, err := ReadingsDocument(goldenBatch(t))
	if err != nil {
		t.Fatalf("CanonicalPayload: unexpected error: %v", err)
	}

	if string(got) != goldenCanonical {
		t.Errorf("canonical bytes do not match A2 §3.1\n got: %s\nwant: %s", got, goldenCanonical)
	}

	// The published byte count is an independent assertion, not a restatement of the
	// string comparison: it is the number an integrator checks first, and a transcription
	// that changed length would fail here even if both sides of the comparison moved.
	if len(got) != goldenBytes {
		t.Errorf("canonical length = %d bytes, A2 §3.1 publishes %d", len(got), goldenBytes)
	}
}

func TestReadingsHash_ReproducesGoldenVector(t *testing.T) {
	got, err := ReadingsHash(goldenBatch(t))
	if err != nil {
		t.Fatalf("ReadingsHash: unexpected error: %v", err)
	}
	if got != goldenHash {
		t.Errorf("readings_hash = %s, A2 §3.1 publishes %s", got, goldenHash)
	}
}

// A2 §2: the canonical instant form is exactly second precision, with no fractional part at
// all — "not even .000". JCS canonicalizes JSON structure and does not reach inside a
// string, so an instant carrying sub-second digits is a DIFFERENT document with a different
// hash, not the same one formatted differently. Postgres holds TIMESTAMPTZ at microsecond
// precision and Go's time.Time at nanosecond, so this is what a database round-trip would
// otherwise change under us.
func TestReadingsDocument_TruncatesSubSecondPrecision(t *testing.T) {
	b := goldenBatch(t)
	// The same instants the vector uses, carrying precision a real clock would supply.
	b.PeriodStart = b.PeriodStart.Add(123456789 * time.Nanosecond)
	b.Readings[0].T = b.Readings[0].T.Add(999999999 * time.Nanosecond)

	got, err := ReadingsDocument(b)
	if err != nil {
		t.Fatalf("CanonicalPayload: unexpected error: %v", err)
	}
	if string(got) != goldenCanonical {
		t.Errorf("sub-second precision reached the canonical bytes\n got: %s\nwant: %s", got, goldenCanonical)
	}
}

// A2 §2 requires truncation toward negative infinity, never rounding: rounding could carry
// an instant across an hour boundary and so change the production_hour a certificate claims.
func TestReadingsDocument_TruncatesRatherThanRounds(t *testing.T) {
	b := goldenBatch(t)
	// 999ms past the hour rounds UP to the next hour, and truncates DOWN to this one.
	b.Readings[0].T = b.Readings[0].T.Add(999 * time.Millisecond)

	got, err := ReadingsDocument(b)
	if err != nil {
		t.Fatalf("CanonicalPayload: unexpected error: %v", err)
	}
	if !strings.Contains(string(got), `"t":"2026-07-01T00:00:00Z"`) {
		t.Errorf("instant did not truncate toward negative infinity; got: %s", got)
	}
}

// A2 §3.1: "each reading's flags is sorted ascending as UTF-8 NFC strings". JCS does not
// reorder arrays, so this ordering is part of the rule rather than something the serializer
// supplies. Two operators sending the same flags in different orders must produce the same
// bytes, or their signatures disagree over identical data.
func TestReadingsDocument_SortsFlagsAscending(t *testing.T) {
	b := goldenBatch(t)
	b.Readings[0].Flags = []string{"TAMPER_EVENT", "ESTIMATED"}

	got, err := ReadingsDocument(b)
	if err != nil {
		t.Fatalf("CanonicalPayload: unexpected error: %v", err)
	}
	if !strings.Contains(string(got), `"flags":["ESTIMATED","TAMPER_EVENT"]`) {
		t.Errorf("flags not sorted ascending; got: %s", got)
	}
}

// A2 §3.1: "flags is always present, as an array, empty when the reading carries none —
// 'absent' and [] are two byte strings for one meaning, and an optional member is exactly
// how a canonical form stops being canonical." A nil slice must serialize as [], not be
// omitted.
func TestReadingsDocument_EmitsEmptyFlagsForNilSlice(t *testing.T) {
	b := goldenBatch(t)
	b.Readings[0].Flags = nil

	got, err := ReadingsDocument(b)
	if err != nil {
		t.Fatalf("CanonicalPayload: unexpected error: %v", err)
	}
	if string(got) != goldenCanonical {
		t.Errorf("nil flags did not serialize as []\n got: %s\nwant: %s", got, goldenCanonical)
	}
}

// The closed-shape emitter and canonical.Marshal are one rule in two places, so they refuse alike: an
// integer outside ±(2^53 − 1) is never emitted (A2 §2), whichever of the two would have written it.
func TestReadingsDocument_RefusesAnIntegerPastTheIJSONRange(t *testing.T) {
	b := goldenBatch(t)
	b.RegisterEndWh, b.RegisterStartWh = 1<<53-1, 1<<53-1-5400
	if _, err := ReadingsDocument(b); err != nil {
		t.Fatalf("register_end_wh at 2^53 − 1: %v, want emitted", err)
	}
	b.RegisterEndWh, b.RegisterStartWh = 1<<53, 1<<53-5400
	if out, err := ReadingsDocument(b); err == nil {
		t.Fatalf("register_end_wh at 2^53 emitted %s; want refused", out)
	}
}

// testBatchSecret is the batch secret every fixture batch carries, and the one A2 §3.1's vectors publish: the 32 bytes
// 0x00 to 0x1f, a value no real gateway would draw (A2 §3.1).
const testBatchSecret = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

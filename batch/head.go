package batch

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/CarboniBank/green-verifier/head"
)

// The three refusals the operator-signed head adds at both meter doors, after the signature check (A4 §5.3, §5.4; A2
// §3.1). Each is 422: the head is well formed and signed, and states something the readings or the deployment do not.
var (
	// ErrHeadMismatch maps to 422 HEAD_MISMATCH: a member of the head differs from what the door recomputes from the
	// readings it received. The error names the member.
	ErrHeadMismatch = errors.New("HEAD_MISMATCH")
	// ErrHeadNetwork maps to 422 HEAD_NETWORK: the head names another network than the deployment's. An operator may
	// use one key on a test network and on the real one, so a head signed for one never anchors on the other.
	ErrHeadNetwork = errors.New("HEAD_NETWORK")
	// ErrHeadKind maps to 422 HEAD_KIND: the ordinary door takes only READ, the corrected re-read route only REREAD.
	ErrHeadKind = errors.New("HEAD_KIND")
)

// Kind is the head kind a door takes: REREAD at the corrected re-read route, READ at the ordinary door.
func Kind(corrected bool) string {
	if corrected {
		return head.KindReread
	}
	return head.KindRead
}

// Intervals is the batch's readings as the head's leaves read them.
func (b Batch) Intervals() []head.Interval {
	out := make([]head.Interval, len(b.Readings))
	for i, r := range b.Readings {
		out[i] = head.Interval{T: r.T, Wh: r.Wh, Flags: r.Flags}
	}
	return out
}

// SaltBatch names the batch for its hours' salts (A2 §3.1): the meter, direction, kind, interval and span the
// head states.
func (b Batch) SaltBatch(kind string) head.Batch {
	return head.Batch{MeterID: b.DeviceID, Direction: b.Direction, Kind: kind, IntervalMinutes: b.IntervalMinutes,
		PeriodStart: b.PeriodStart, PeriodEnd: b.PeriodEnd}
}

// BuildHead derives the head a batch's readings state (A2 §3.1): the span and the meter as sent, the total and the
// hourly leaves summed from the readings, and readings_hash over the readings document. It is what a signer signs and
// what the door holds a sent head to.
func BuildHead(b Batch, kind, network string) (head.Head, error) {
	rh, err := ReadingsHash(b)
	if err != nil {
		return head.Head{}, err
	}
	leaves, err := head.Leaves(b.SaltBatch(kind), b.Intervals(), b.BatchSecret)
	if err != nil {
		return head.Head{}, err
	}
	var total int64
	for _, r := range b.Readings {
		total += r.Wh
	}
	h := head.Head{
		OperatorID: b.OperatorID, MeterID: b.DeviceID, Direction: b.Direction, Kind: kind, Network: network,
		IntervalMinutes: b.IntervalMinutes, PeriodStart: b.PeriodStart.UTC(), PeriodEnd: b.PeriodEnd.UTC(),
		RecordCount: len(b.Readings), TotalWh: total, ReadingsHash: rh,
		HourCount: len(leaves), HoursRoot: head.Root(leaves),
	}
	if _, err := h.Payload(); err != nil {
		return head.Head{}, err
	}
	return h, nil
}

// CheckHead holds the head the operator sent and signed to the head its readings state, then to the deployment's
// network, then to the door's kind — A4 §5.3's three refusals, in that order. The batch has passed Validate, so the
// recomputation cannot fail on the readings' own arithmetic.
func CheckHead(sent head.Head, b Batch, corrected bool, network string) error {
	want, err := BuildHead(b, sent.Kind, sent.Network)
	if err != nil {
		return fmt.Errorf("%w: the head cannot be recomputed from the readings: %v", ErrHeadMismatch, err)
	}
	for _, m := range []struct {
		name      string
		got, want any
	}{
		{"operator_id", sent.OperatorID, want.OperatorID},
		{"meter_id", sent.MeterID, want.MeterID},
		{"direction", sent.Direction, want.Direction},
		{"interval_minutes", sent.IntervalMinutes, want.IntervalMinutes},
		{"period_start", Instant(sent.PeriodStart), Instant(want.PeriodStart)},
		{"period_end", Instant(sent.PeriodEnd), Instant(want.PeriodEnd)},
		{"record_count", sent.RecordCount, want.RecordCount},
		{"total_wh", sent.TotalWh, want.TotalWh},
		{"readings_hash", sent.ReadingsHash, want.ReadingsHash},
		{"hour_count", sent.HourCount, want.HourCount},
		{"hours_root", sent.HoursRoot, want.HoursRoot},
	} {
		if m.got != m.want {
			return fmt.Errorf("%w: the head's %s is %v; the readings state %v", ErrHeadMismatch, m.name, m.got, m.want)
		}
	}
	if sent.Network != network {
		return fmt.Errorf("%w: the head names %q; this registry anchors to %q", ErrHeadNetwork, sent.Network, network)
	}
	if k := Kind(corrected); sent.Kind != k {
		return fmt.Errorf("%w: this door takes a %s head, and the head is %s", ErrHeadKind, k, sent.Kind)
	}
	return nil
}

// NewBatchSecret draws a batch secret: 256 bits from the system's cryptographic random source, as 64 lower-case hex
// digits (A2 §3.1). A gateway draws a fresh one for every send and keeps none: a re-send carrying
// another secret is recognised by its readings, not by its secret (A4 §5.1).
func NewBatchSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("drawing a batch secret: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// RetryHash is the door's private retry identity (A4 §5.1): SHA-256 over the readings document without its
// batch secret — the operator, meter, direction, span, registers and readings. A re-send of the same readings under a
// fresh secret matches it and is answered with the original batch. It is the registry's own comparison value and is
// never published, carried to a holder or logged; the published `readings_hash` is the one over the whole
// document, secret included.
func RetryHash(b Batch) (string, error) {
	b.BatchSecret = ""
	doc, err := retryDocument(b)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(doc)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

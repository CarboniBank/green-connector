package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/CarboniBank/green-connector/batch"
	"github.com/CarboniBank/green-verifier/head"
)

// decodeBody reads a body the way the door does (A4 §5.1, §1.8): the thirteen members and nothing else, every head
// member required and in its domain, an instant with a fractional second refused. It is the test door's reader; the
// registry's own decoder is held to the same bodies by the fixtures under testdata/bodies, which the registry's tests
// feed to its door.
func decodeBody(raw []byte) (batch.Batch, head.Head, string, error) {
	var d struct {
		DeviceID        *string `json:"device_id"`
		OperatorID      *string `json:"operator_id"`
		Direction       *string `json:"direction"`
		IntervalMinutes *int    `json:"interval_minutes"`
		PeriodStart     *string `json:"period_start"`
		PeriodEnd       *string `json:"period_end"`
		RegisterStartWh *int64  `json:"register_start_wh"`
		RegisterEndWh   *int64  `json:"register_end_wh"`
		BatchSecret     *string `json:"batch_secret"`
		Readings        []struct {
			T     *string  `json:"t"`
			Wh    *int64   `json:"wh"`
			Flags []string `json:"flags"`
		} `json:"readings"`
		Head             map[string]json.RawMessage `json:"head"`
		DeviceSignatures map[string]string          `json:"device_signatures"`
		OperatorSig      *string                    `json:"operator_batch_signature"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return batch.Batch{}, head.Head{}, "", err
	}
	if dec.More() {
		return batch.Batch{}, head.Head{}, "", fmt.Errorf("the body carries more than one JSON value")
	}
	if d.DeviceID == nil || d.OperatorID == nil || d.Direction == nil || d.IntervalMinutes == nil || d.PeriodStart == nil ||
		d.PeriodEnd == nil || d.RegisterStartWh == nil || d.RegisterEndWh == nil || d.BatchSecret == nil ||
		d.Readings == nil || d.Head == nil || d.OperatorSig == nil {
		return batch.Batch{}, head.Head{}, "", fmt.Errorf("the body is missing a member of A4 §5.1")
	}
	instant := func(member, v string) (time.Time, error) {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil || t.Nanosecond() != 0 {
			return time.Time{}, fmt.Errorf("member %q: %q is not a whole-second RFC 3339 instant", member, v)
		}
		return t, nil
	}
	b := batch.Batch{OperatorID: *d.OperatorID, DeviceID: *d.DeviceID, Direction: *d.Direction,
		IntervalMinutes: *d.IntervalMinutes, RegisterStartWh: *d.RegisterStartWh, RegisterEndWh: *d.RegisterEndWh,
		BatchSecret: *d.BatchSecret}
	var err error
	if b.PeriodStart, err = instant("period_start", *d.PeriodStart); err != nil {
		return batch.Batch{}, head.Head{}, "", err
	}
	if b.PeriodEnd, err = instant("period_end", *d.PeriodEnd); err != nil {
		return batch.Batch{}, head.Head{}, "", err
	}
	for i, r := range d.Readings {
		if r.T == nil || r.Wh == nil || r.Flags == nil {
			return batch.Batch{}, head.Head{}, "", fmt.Errorf("reading %d is missing t, wh or flags", i)
		}
		t, err := instant("readings.t", *r.T)
		if err != nil {
			return batch.Batch{}, head.Head{}, "", err
		}
		b.Readings = append(b.Readings, batch.Reading{T: t, Wh: *r.Wh, Flags: r.Flags})
	}
	// The head, member for member, through head.Parse — the one reader every party uses.
	m := map[string]any{}
	for _, k := range []string{"operator_id", "meter_id", "direction", "kind", "network", "period_start", "period_end",
		"readings_hash", "hours_root"} {
		var s string
		if v, ok := d.Head[k]; !ok || json.Unmarshal(v, &s) != nil {
			return batch.Batch{}, head.Head{}, "", fmt.Errorf("member \"head.%s\" is required, a string", k)
		}
		m[k] = s
	}
	for _, k := range []string{"interval_minutes", "record_count", "total_wh", "hour_count"} {
		var n int64
		if v, ok := d.Head[k]; !ok || json.Unmarshal(v, &n) != nil {
			return batch.Batch{}, head.Head{}, "", fmt.Errorf("member \"head.%s\" is required, an integer", k)
		}
		m[k] = json.Number(strconv.FormatInt(n, 10))
	}
	if len(d.Head) != len(m) {
		return batch.Batch{}, head.Head{}, "", fmt.Errorf("the head carries a member outside A2 §3.1's thirteen")
	}
	h, err := head.Parse(m)
	if err != nil {
		return batch.Batch{}, head.Head{}, "", fmt.Errorf("member \"head\": %w", err)
	}
	return b, h, *d.OperatorSig, nil
}

package main

import (
	"encoding/json"
	"net/http"
	neturl "net/url"
	"strings"
	"time"
)

// statusURL is A4 §5.2's anchor-status read for one batch, on the door's own listener.
func statusURL(door, id string) string {
	u, err := neturl.Parse(door)
	if err != nil {
		return ""
	}
	u.Path = doorPath + "/" + id
	u.RawPath = doorPath + "/" + neturl.PathEscape(id)
	return u.String()
}

// pollAnchors reads A4 §5.2 for every journalled batch still PENDING and journals each one found ANCHORED with its
// topic_a_seq (A4 §5.5): the operator's own record that its submission anchored. A poll never re-sends. One the
// registry does not answer, or answers 429 or 5xx, ends the polling for this run and leaves the rest PENDING for the
// next. So does a 401 or 403: on this read those answer the operator's ACCOUNT — a certificate naming no account
// (UNAUTHENTICATED), a suspended one (FORBIDDEN), an unverified one (KYC_REQUIRED), A4 §5.3 steps 1–2 — and are the
// same for every batch, so polling the rest would spend a request on each for the same answer. Any other answer leaves
// that batch PENDING and goes on.
//
// One answer is the run's fault: 404 BATCH_NOT_FOUND for a batch the journal holds accepted. The registry no longer
// holds a batch it answered 201, 202 or 200 for under this operator, which only the gateway can know for a batch lost
// before it anchored. Each is returned in lost, the polling goes on, and the run ends exit 1 after its pass (A4 §5.5,
// decision-log E365). Nothing is re-sent: a batch that had anchored is an on-chain orphan the registry restores from
// its archive (A2 §4.4), and a re-send would anchor the same readings a second time.
func (g *gateway) pollAnchors() (anchored int, lost []entry, err error) {
	for _, e := range g.j.unanchored() {
		url := statusURL(g.doorURL, e.IngestBatchID)
		status, body, gerr := g.get(url)
		if tlsRefusal(gerr) {
			// The pass that follows meets the same refusal at its first read or post and ends the run as a fault.
			g.log.Warn("the anchor-status read's TLS handshake was refused, which no retry cures; the rest stay PENDING",
				"ingest_batch_id", e.IngestBatchID, "error", errText(gerr))
			return anchored, lost, nil
		}
		if gerr != nil || status == http.StatusTooManyRequests || status >= 500 {
			g.log.Warn("the anchor-status read was not answered; the rest stay PENDING for the next run",
				"ingest_batch_id", e.IngestBatchID, "http_status", status, "error", errText(gerr))
			return anchored, lost, nil
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			g.log.Warn("the anchor-status read refuses the operator's account; no batch is polled again this run, and "+
				"the rest stay PENDING for the next", "ingest_batch_id", e.IngestBatchID, "http_status", status,
				"door_error_code", refusalCode(body))
			return anchored, lost, nil
		}
		if status == http.StatusNotFound && refusalCode(body) == "BATCH_NOT_FOUND" {
			g.log.Warn("the registry no longer holds a batch it accepted; nothing is re-sent, and the run ends as a fault",
				"ingest_batch_id", e.IngestBatchID, "series", Series{Meter: e.Meter, Direction: e.Direction}.String(),
				"meter_serial", e.MeterSerial, "period_start", e.PeriodStart, "period_end", e.PeriodEnd,
				"accepted_at", e.At, "http_status", status)
			lost = append(lost, e)
			continue
		}
		var doc struct {
			IngestBatchID string `json:"ingest_batch_id"`
			Status        string `json:"status"`
			TopicASeq     int64  `json:"topic_a_seq"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &doc) != nil || doc.IngestBatchID != e.IngestBatchID {
			g.log.Warn("the anchor-status read answered outside A4 §5.2; the batch stays PENDING",
				"ingest_batch_id", e.IngestBatchID, "http_status", status)
			continue
		}
		if !strings.EqualFold(doc.Status, "ANCHORED") || doc.TopicASeq <= 0 {
			continue
		}
		a := entry{At: g.now().UTC().Format(time.RFC3339), Meter: e.Meter, MeterSerial: e.MeterSerial,
			Direction: e.Direction, PeriodStart: e.PeriodStart, PeriodEnd: e.PeriodEnd, IntervalMinutes: e.IntervalMinutes,
			ReadingsHash: e.ReadingsHash, HTTPStatus: status, Outcome: outcomeAnchored, IngestBatchID: e.IngestBatchID,
			Status: "ANCHORED", TopicASeq: doc.TopicASeq}
		if err := g.j.record(a); err != nil {
			return anchored, lost, err
		}
		anchored++
	}
	return anchored, lost, nil
}

// refusalCode is the `error_code` a refusal body names, as read; empty for a body that is no refusal.
func refusalCode(body []byte) string {
	var doc struct {
		ErrorCode string `json:"error_code"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return ""
	}
	return doc.ErrorCode
}

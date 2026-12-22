package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"strconv"
	"time"

	"github.com/CarboniBank/green-connector/batch"
)

// doorPath is the one route the gateway posts to: the meter door's submission route (A4 §5.1). The listener's two reads
// the gateway also makes — the anchor status (§5.2) and the device map (§5.6) — are over the same mTLS client.
const doorPath = "/v1/meter-batches"

// meterDoor refuses a URL that is not the mTLS meter door's: https, and the submission route alone.
func meterDoor(raw string) error {
	u, err := neturl.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != doorPath || u.RawQuery != "" {
		return fmt.Errorf("-url %q is not the meter door: the gateway posts only to https://<ingest host>%s over mTLS (A4 §1.2, §5.1)", raw, doorPath)
	}
	return nil
}

// mtlsClient is the client the door is posted and read with, and the client certificate's leaf, which the start holds
// to -operator and to the clock (checkClientCert).
func mtlsClient(caFile, certFile, keyFile string) (*http.Client, *x509.Certificate, error) {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the CA bundle: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, nil, fmt.Errorf("the CA bundle %s holds no certificate", caFile)
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("loading the client certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, nil, fmt.Errorf("reading the client certificate %s: %w", certFile, err)
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		// A redirect is not the door's answer, nor the listener's: it is read as the answer it is — outside the contract
		// for a post (A4 §5.5), a status other than 200 for the map and the anchor-status reads — never followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs: pool, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12,
		}},
	}, leaf, nil
}

// certNearExpiry is how long before the client certificate's expiry the gateway starts saying so at every start: the
// door's own bound for `operator_cert_near_expiry` (A6 §1, *Operator CA key*), which reaches Carboni and not the
// operator.
const certNearExpiry = 30 * 24 * time.Hour

// checkClientCert is the start's judgment on the client certificate it loaded (A4 §5.5), before anything is read or
// sent. The door compares the certificate's CN with the head's `operator_id` exactly (§5.3 step 1), so a -operator that
// is not the CN would have every batch of every meter signed and then refused OPERATOR_MISMATCH. The door refuses an
// expired certificate at the handshake, on every pass until it is renewed, so the start says so by name instead. The
// returned warning is empty outside certNearExpiry of the expiry.
func checkClientCert(leaf *x509.Certificate, operator string, now time.Time) (warning string, err error) {
	if cn := leaf.Subject.CommonName; cn != operator {
		return "", fmt.Errorf("-operator %q is not the client certificate's CN %q: the door holds every batch's "+
			"operator_id to the certificate (A4 §5.3 step 1), so nothing is signed or sent", operator, cn)
	}
	if !now.Before(leaf.NotAfter) {
		return "", fmt.Errorf("the client certificate expired at %s: the door refuses it at the handshake, so nothing "+
			"is sent until a renewed one is installed — a new request, `gateway csr` (A4 §1.2, A6 §1)",
			leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	if left := leaf.NotAfter.Sub(now); left <= certNearExpiry {
		return fmt.Sprintf("the client certificate expires at %s, in %d day(s): renew it with a new request, "+
			"`gateway csr`, before the door refuses it", leaf.NotAfter.UTC().Format(time.RFC3339), int(left.Hours()/24)), nil
	}
	return "", nil
}

// tlsRefusal reports whether a transport error is a TLS handshake that was REFUSED, by either end: this side could not
// verify the door's certificate against its CA bundle, or the door answered with a TLS alert — an expired, revoked or
// unknown client certificate among them (A4 §1.2). Neither heals with time, so neither is a transient fault (A4
// §5.5): retried each pass it would report success on the unit until the readings left the window. crypto/tls exports
// no type for a peer's alert on a TCP connection; it reports one as a *net.OpError whose Op is "remote error".
func tlsRefusal(err error) bool {
	if err == nil {
		return false
	}
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	if errors.As(err, &verify) || errors.As(err, &unknown) || errors.As(err, &invalid) || errors.As(err, &host) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "remote error"
}

type wireReading struct {
	T     string   `json:"t"`
	Wh    int64    `json:"wh"`
	Flags []string `json:"flags"`
}

// wire is A4 §5.1's body: the readings document's nine members, the operator-signed head and the operator's signature
// over the head (A2 §3.1). `device_signatures` is optional and a head-end export carries none, so the gateway sends none.
type wire struct {
	DeviceID        string         `json:"device_id"`
	OperatorID      string         `json:"operator_id"`
	Direction       string         `json:"direction"`
	IntervalMinutes int            `json:"interval_minutes"`
	PeriodStart     string         `json:"period_start"`
	PeriodEnd       string         `json:"period_end"`
	RegisterStartWh int64          `json:"register_start_wh"`
	RegisterEndWh   int64          `json:"register_end_wh"`
	BatchSecret     string         `json:"batch_secret"`
	Readings        []wireReading  `json:"readings"`
	Head            map[string]any `json:"head"`
	OperatorSig     string         `json:"operator_batch_signature"`
}

func wireBody(b batch.Batch, h map[string]any, sig string) wire {
	rs := make([]wireReading, len(b.Readings))
	for i, r := range b.Readings {
		rs[i] = wireReading{T: r.T.UTC().Format(time.RFC3339), Wh: r.Wh, Flags: r.Flags}
	}
	return wire{
		DeviceID: b.DeviceID, OperatorID: b.OperatorID, Direction: b.Direction,
		IntervalMinutes: b.IntervalMinutes,
		PeriodStart:     b.PeriodStart.UTC().Format(time.RFC3339),
		PeriodEnd:       b.PeriodEnd.UTC().Format(time.RFC3339),
		RegisterStartWh: b.RegisterStartWh, RegisterEndWh: b.RegisterEndWh, BatchSecret: b.BatchSecret,
		Readings: rs, Head: h, OperatorSig: sig,
	}
}

// answer is what the door said to one post.
type answer struct {
	status        int
	ingestBatchID string
	batchStatus   string
	errorCode     string
	retryAfter    time.Duration
	transportErr  error
}

// post sends one body and reads the answer, never retrying: the retry policy is the caller's.
func post(client *http.Client, url string, body []byte) answer {
	resp, err := client.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return answer{transportErr: err}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return answer{transportErr: fmt.Errorf("reading the door's answer: %w", err)}
	}
	a := answer{status: resp.StatusCode}
	var doc struct {
		IngestBatchID string `json:"ingest_batch_id"`
		Status        string `json:"status"`
		ErrorCode     string `json:"error_code"`
	}
	// A body that is not JSON (an edge's error page) names no batch and no code; the status still decides.
	if err := json.Unmarshal(raw, &doc); err == nil {
		a.ingestBatchID, a.batchStatus, a.errorCode = doc.IngestBatchID, doc.Status, doc.ErrorCode
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
		a.retryAfter = time.Duration(s) * time.Second
	}
	return a
}

// transient reports whether an answer is one a retry can change: no answer at all, back-pressure, or a server fault.
// A 4xx is the door's judgment, and the same bytes sent again are judged the same (A4 §5.3); any other answer the door's
// contract does not give is the run's fault, never a refusal (A4 §5.5) — a refused TLS handshake among them.
func (a answer) transient() bool {
	if a.transportErr != nil {
		return !tlsRefusal(a.transportErr)
	}
	switch a.status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

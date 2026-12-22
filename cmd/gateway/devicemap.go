package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"strings"
	"time"
)

// THE DEVICE MAP READ (A4 §5.6, decision-log E350): GET /v1/meter-devices on the meter door's mTLS listener, under the
// identity the gateway submits with, at the start of every run — as the scheme read is. A run that cannot read it
// sends nothing: no answer, 429 or 5xx ends the run as a transient fault does (exit 3), and a body that is not A4 §5.6's,
// or a TLS handshake either end refused, ends it as a fault (exit 1).

// deviceMapPath is the map read's route (A4 §5.6).
const deviceMapPath = "/v1/meter-devices"

// mapPageLimit is A4 §1.6's server maximum: the map is read in as few pages as the registry will serve.
const mapPageLimit = 200

// maxMapPages bounds the paging, so a cursor that never ends cannot hold the run.
const maxMapPages = 1000

// deviceMapFileHeader is the CSV form of a -device-map file, the four members of A4 §5.6 in order. The same file may
// instead hold A4 §5.6's JSON body as served.
const deviceMapFileHeader = "device_id,physical_serial,direction,accepts_from"

// errMapTransient marks a map read the registry did not answer, or answered 429 or 5xx (A4 §5.5).
var errMapTransient = errors.New("the registry did not answer the device-map read")

// deviceMapURL refuses a URL that is not the map read on the meter door's listener: https, the route alone, no query.
func deviceMapURL(raw string) error {
	u, err := neturl.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != deviceMapPath || u.RawQuery != "" || u.User != nil {
		return fmt.Errorf("-device-map-url %q is not the device-map read: the gateway reads it only from "+
			"https://<ingest host>%s over mTLS (A4 §1.2, §5.6)", raw, deviceMapPath)
	}
	return nil
}

// mapDoc is A4 §5.6's body: A4 §1.6's envelope, each row four members and no other.
type mapDoc struct {
	Data       []mapWireRow `json:"data"`
	NextCursor *string      `json:"next_cursor"`
}

type mapWireRow struct {
	DeviceID       string `json:"device_id"`
	PhysicalSerial string `json:"physical_serial"`
	Direction      string `json:"direction"`
	AcceptsFrom    string `json:"accepts_from"`
}

func (w mapWireRow) row(where string) (mapRow, error) {
	af, err := time.Parse(time.RFC3339Nano, w.AcceptsFrom)
	if err != nil {
		return mapRow{}, fmt.Errorf("the device map %s: %s: accepts_from %q is not an RFC 3339 instant", where,
			w.DeviceID, w.AcceptsFrom)
	}
	return mapRow{DeviceID: w.DeviceID, Serial: w.PhysicalSerial, Direction: w.Direction, AcceptsFrom: af.UTC()}, nil
}

// decodeMapDoc reads one page strictly: a member A4 §5.6 does not name is not its body.
func decodeMapDoc(body []byte) (mapDoc, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var doc mapDoc
	if err := dec.Decode(&doc); err != nil {
		return mapDoc{}, err
	}
	if dec.More() {
		return mapDoc{}, errors.New("trailing data after the body")
	}
	if doc.Data == nil {
		return mapDoc{}, errors.New("no data member")
	}
	return doc, nil
}

// readDeviceMap pages the map read over the gateway's mTLS client (get). Every page must answer 200 with A4 §5.6's body.
func readDeviceMap(get schemeGet, url string) (*deviceMap, error) {
	var rows []mapRow
	seen := map[string]bool{}
	next := ""
	for page := 1; ; page++ {
		if page > maxMapPages {
			return nil, fmt.Errorf("the device map %s did not end after %d pages", url, maxMapPages)
		}
		q := neturl.Values{"limit": {fmt.Sprint(mapPageLimit)}}
		if next != "" {
			q.Set("cursor", next)
		}
		status, body, err := get(url + "?" + q.Encode())
		if tlsRefusal(err) {
			// Not a transient fault: a certificate the other end refuses is refused on every pass (A4 §5.5).
			return nil, fmt.Errorf("the device map %s: the TLS handshake was refused, which no retry cures — check the "+
				"client certificate (expired, revoked, or not this operator CA's) and the CA bundle: %v", url, err)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", errMapTransient, url, err)
		}
		if status == http.StatusTooManyRequests || status >= 500 {
			return nil, fmt.Errorf("%w: %s answered %d", errMapTransient, url, status)
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("the device map %s answered %d, want 200 (A4 §5.6)", url, status)
		}
		doc, err := decodeMapDoc(body)
		if err != nil {
			return nil, fmt.Errorf("the device map %s: page %d is not A4 §5.6's body: %w", url, page, err)
		}
		for _, w := range doc.Data {
			r, err := w.row(url)
			if err != nil {
				return nil, err
			}
			rows = append(rows, r)
		}
		if doc.NextCursor == nil {
			break
		}
		if *doc.NextCursor == "" || seen[*doc.NextCursor] {
			return nil, fmt.Errorf("the device map %s: page %d's next_cursor %q is empty or repeats", url, page, *doc.NextCursor)
		}
		seen[*doc.NextCursor] = true
		next = *doc.NextCursor
	}
	return newDeviceMap(rows, url)
}

// readDeviceMapFile reads a -device-map snapshot: A4 §5.6's JSON body as served (one page, next_cursor null), or the CSV
// form with deviceMapFileHeader, as the operator console's download writes it. It stands in on a dry run or a host
// that cannot reach the listener, and is current only until the next registration changes (A4 §5.5).
func readDeviceMapFile(path string) (*deviceMap, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-device-map: %w", err)
	}
	var rows []mapRow
	if t := bytes.TrimSpace(raw); len(t) > 0 && t[0] == '{' {
		doc, err := decodeMapDoc(raw)
		if err != nil {
			return nil, fmt.Errorf("-device-map %s is not A4 §5.6's body: %w", path, err)
		}
		if doc.NextCursor != nil {
			return nil, fmt.Errorf("-device-map %s is one page of several (next_cursor is set): a snapshot holds the "+
				"whole map", path)
		}
		for _, w := range doc.Data {
			r, err := w.row(path)
			if err != nil {
				return nil, err
			}
			rows = append(rows, r)
		}
		return newDeviceMap(rows, path)
	}
	r := csv.NewReader(bytes.NewReader(raw))
	r.FieldsPerRecord = 4
	head, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("-device-map %s: reading the header: %w", path, err)
	}
	if strings.Join(head, ",") != deviceMapFileHeader {
		return nil, fmt.Errorf("-device-map %s: the header is %q, want %q, or A4 §5.6's JSON body", path,
			strings.Join(head, ","), deviceMapFileHeader)
	}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		line, _ := r.FieldPos(0)
		if err != nil {
			return nil, fmt.Errorf("-device-map %s: %w", path, err)
		}
		row, err := mapWireRow{DeviceID: rec[0], PhysicalSerial: rec[1], Direction: rec[2], AcceptsFrom: rec[3]}.
			row(fmt.Sprintf("%s:%d", path, line))
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return newDeviceMap(rows, path)
}

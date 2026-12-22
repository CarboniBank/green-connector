package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/CarboniBank/green-connector/normal"
)

// THE SERIAL MAPPER (A4 §5.5, decision-log E350). A head-end names a meter by its serial; the door and the signed head
// name it by its device code. A serial-keyed source's series are mapped to the device code of the meter's LIVE
// registration before anything is signed, so the attribution is the operator's own act — never the door's. The map is
// the registry's (A4 §5.6), read at the start of every run; the gateway computes nothing from a serial but its normal
// form, and no blind index or digest of it.

// mapRow is one row of the device map, A4 §5.6's four members.
type mapRow struct {
	DeviceID    string
	Serial      string
	Direction   string // the registered direction: EXPORT, IMPORT or BIDIRECTIONAL
	AcceptsFrom time.Time
}

// admits reports whether the registered direction admits a series' direction (A4 §5.3 step 7).
func (r mapRow) admits(direction string) bool {
	return r.Direction == "BIDIRECTIONAL" || r.Direction == direction
}

// deviceMap is the map keyed by normal-form serial.
type deviceMap struct {
	bySerial map[string]mapRow
	source   string // where it was read: the -device-map-url or the -device-map file
}

// newDeviceMap holds the rows to A4 §5.6's shape: four members, each well formed, the serial already in normal form, and
// no serial or device listed twice. A map that breaks any of these is not the registry's, and the run is a fault.
func newDeviceMap(rows []mapRow, source string) (*deviceMap, error) {
	m := &deviceMap{bySerial: map[string]mapRow{}, source: source}
	devices := map[string]bool{}
	for i, r := range rows {
		switch {
		case r.DeviceID == "" || strings.ContainsAny(r.DeviceID, " \t\r\n"):
			return nil, fmt.Errorf("the device map %s: row %d: device_id %q is not a device code", source, i+1, r.DeviceID)
		case r.Serial == "":
			return nil, fmt.Errorf("the device map %s: row %d (%s): physical_serial is empty", source, i+1, r.DeviceID)
		case normal.Serial(r.Serial) != r.Serial:
			return nil, fmt.Errorf("the device map %s: row %d (%s): physical_serial %q is not in A1's normal form "+
				"(A4 §5.6)", source, i+1, r.DeviceID, r.Serial)
		case r.Direction != "EXPORT" && r.Direction != "IMPORT" && r.Direction != "BIDIRECTIONAL":
			return nil, fmt.Errorf("the device map %s: row %d (%s): direction %q, want EXPORT, IMPORT or BIDIRECTIONAL",
				source, i+1, r.DeviceID, r.Direction)
		case r.AcceptsFrom.IsZero():
			return nil, fmt.Errorf("the device map %s: row %d (%s): no accepts_from", source, i+1, r.DeviceID)
		}
		// A serial is unique among live registrations (BR-DEV-02, A1 uq_dev_physical_serial), so a map listing one
		// twice is not the registry's: the run sends nothing rather than choose (A4 §5.5).
		if prev, dup := m.bySerial[r.Serial]; dup {
			return nil, fmt.Errorf("the device map %s lists serial %s twice (%s and %s): nothing is sent (A4 §5.5)",
				source, r.Serial, prev.DeviceID, r.DeviceID)
		}
		if devices[r.DeviceID] {
			return nil, fmt.Errorf("the device map %s lists device %s twice: nothing is sent", source, r.DeviceID)
		}
		devices[r.DeviceID] = true
		m.bySerial[r.Serial] = r
	}
	return m, nil
}

// farFuture bounds a read of "every interval from here on".
var farFuture = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// mappedSource presents a serial-keyed source as device-code series, through the map. Its refusals are the serials
// the map does not list and the directions a registration does not admit: each refuses that serial's intervals at
// the source, and the run exits 2 (A4 §5.5).
type mappedSource struct {
	src     Source
	series  []Series
	under   map[Series]Series // device-code series → the source's serial-keyed series
	rows    map[Series]mapRow
	refused []string
}

func mapSource(src Source, m *deviceMap) (*mappedSource, error) {
	ms := &mappedSource{src: src, under: map[Series]Series{}, rows: map[Series]mapRow{}}
	for _, s := range src.Series() {
		serial := normal.Serial(s.Meter)
		row, ok := m.bySerial[serial]
		if !ok {
			ms.refused = append(ms.refused, fmt.Sprintf("serial %s (%s) is not in the device map %s: no live "+
				"registration names this operator's Measurement Body for it, so its intervals are not sent", serial,
				s.Direction, m.source))
			continue
		}
		if !row.admits(s.Direction) {
			ms.refused = append(ms.refused, fmt.Sprintf("serial %s is %s, registered %s: its %s intervals are not "+
				"sent (A4 §5.3 step 7)", serial, row.DeviceID, row.Direction, s.Direction))
			continue
		}
		d := Series{Meter: row.DeviceID, Direction: s.Direction}
		if prev, dup := ms.under[d]; dup {
			return nil, fmt.Errorf("the source names %s as both %q and %q, which are one serial in A1's normal form: "+
				"the source must state each meter's interval once", d, prev.Meter, s.Meter)
		}
		ms.under[d], ms.rows[d] = s, row
		ms.series = append(ms.series, d)
	}
	return ms, nil
}

// Dropped counts the source's intervals of s from `from` up to accepts_from. Such an interval belongs to no live
// registration of the serial — a reused serial's earlier life, or the plant before its commissioning — so it is never
// sent and never refused (A4 §5.5). The caller passes the window's floor: an interval older than the window would not
// be sent whatever the map said, so it is not counted as dropped by the map.
func (m *mappedSource) Dropped(s Series, from time.Time) (int, error) {
	u, ok := m.under[s]
	if !ok {
		return 0, fmt.Errorf("the device map resolves nothing to %s", s)
	}
	af := m.rows[s].AcceptsFrom
	if !from.Before(af) {
		return 0, nil
	}
	before, err := m.src.Intervals(u, from, af)
	return len(before), err
}

func (m *mappedSource) Name() string     { return m.src.Name() }
func (m *mappedSource) Series() []Series { return m.series }

// Serial is the meter's serial, in normal form, for the journal.
func (m *mappedSource) Serial(s Series) string { return m.rows[s].Serial }

func (m *mappedSource) First(s Series) (time.Time, bool, error) {
	ivs, err := m.Intervals(s, time.Time{}, farFuture)
	if err != nil || len(ivs) == 0 {
		return time.Time{}, false, err
	}
	return ivs[0].Start, true, nil
}

func (m *mappedSource) Intervals(s Series, from, to time.Time) ([]Interval, error) {
	u, ok := m.under[s]
	if !ok {
		return nil, fmt.Errorf("the device map resolves nothing to %s", s)
	}
	if af := m.rows[s].AcceptsFrom; from.Before(af) {
		from = af
	}
	if !from.Before(to) {
		return nil, nil
	}
	return m.src.Intervals(u, from, to)
}

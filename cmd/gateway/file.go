package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/CarboniBank/green-connector/batch"
	"github.com/CarboniBank/green-connector/normal"
)

// deviceCodeForm is the form of a device code as the signed head names it (A2 §3.1): the form the hourly salt admits
// (github.com/CarboniBank/green-verifier/head). A `meter_id` outside it cannot be signed, so it is refused where it is read.
var deviceCodeForm = regexp.MustCompile(`^[A-Z0-9]+(-[A-Z0-9]+)*$`)

// fileHeader and fileSerialHeader are the interchange format's two headers, exactly (A4 §5.5): a file names its meters
// by device code, or by serial, which the device map resolves (decision-log E350). It is CARBONI'S interchange format,
// not EEHC's: the Head End System specification (EDMS 20-500-1) requires report exports in XML, CSV, Excel, Word and
// PDF at the least (EDMS 20-500-1 §4.4) and MultiSpeak towards an MDMS (EDMS 20-500-1 §8), but states no column layout, so nothing here claims to
// read a DisCo's file as it comes. A head-end's own export is read by an export profile (profile.go).
const (
	fileHeader       = "meter_id,direction,interval_start,interval_minutes,wh,register_end_wh,flags"
	fileSerialHeader = "meter_serial,direction,interval_start,interval_minutes,wh,register_end_wh,flags"
)

// fileSource reads every interval of an export file, or of every `*.csv` in a directory, once per run.
type fileSource struct {
	series   []Series
	data     map[Series][]Interval
	bySerial bool // the files carry the meter_serial header: each Series.Meter is a serial in A1's normal form
}

func (f *fileSource) Name() string        { return "file" }
func (f *fileSource) Series() []Series    { return f.series }
func (f *fileSource) KeyedBySerial() bool { return f.bySerial }

func (f *fileSource) First(s Series) (time.Time, bool, error) {
	ivs := f.data[s]
	if len(ivs) == 0 {
		return time.Time{}, false, nil
	}
	return ivs[0].Start, true, nil
}

func (f *fileSource) Intervals(s Series, from, to time.Time) ([]Interval, error) {
	var out []Interval
	for _, iv := range f.data[s] {
		if !iv.Start.Before(from) && iv.Start.Before(to) {
			out = append(out, iv)
		}
	}
	return out, nil
}

// openFileSource reads path — a file, or a directory whose `*.csv` files are read in name order — whole. Any row it
// cannot read refuses the source, naming the file and line: a row skipped would be a reading silently never sent.
func openFileSource(path string) (*fileSource, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("-file: %w", err)
	}
	files := []string{path}
	if st.IsDir() {
		if files, err = filepath.Glob(filepath.Join(path, "*.csv")); err != nil {
			return nil, err
		}
		sort.Strings(files)
	}
	src := &fileSource{data: map[Series][]Interval{}}
	seen := map[Series]map[int64]Interval{}
	var byID, bySerial []string
	for _, name := range files {
		serial, err := src.read(name, seen)
		if err != nil {
			return nil, err
		}
		if serial {
			bySerial = append(bySerial, name)
		} else {
			byID = append(byID, name)
		}
	}
	// One mode per source: a directory whose files name meters both ways would sign some under device codes the
	// operator chose and some under codes the map chose, with nothing to say which (A4 §5.5).
	if len(byID) > 0 && len(bySerial) > 0 {
		return nil, fmt.Errorf("-file %s mixes the two headers: by meter_id %s; by meter_serial %s (A4 §5.5)", path,
			strings.Join(byID, ", "), strings.Join(bySerial, ", "))
	}
	src.bySerial = len(bySerial) > 0
	for s, ivs := range src.data {
		sort.Slice(ivs, func(i, j int) bool { return ivs[i].Start.Before(ivs[j].Start) })
		src.series = append(src.series, s)
	}
	sort.Slice(src.series, func(i, j int) bool { return src.series[i].String() < src.series[j].String() })
	return src, nil
}

// read folds one file in and reports whether it names meters by serial.
func (f *fileSource) read(name string, seen map[Series]map[int64]Interval) (serial bool, err error) {
	fh, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, fh.Close()) }()
	r := csv.NewReader(fh)
	r.FieldsPerRecord = 7
	head, err := r.Read()
	if err != nil {
		return false, fmt.Errorf("%s: reading the header: %w", name, err)
	}
	switch strings.Join(head, ",") {
	case fileHeader:
	case fileSerialHeader:
		serial = true
	default:
		return false, fmt.Errorf("%s: the header is %q, want %q or %q (A4 §5.5)", name, strings.Join(head, ","),
			fileHeader, fileSerialHeader)
	}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return serial, nil
		}
		line, _ := r.FieldPos(0)
		if err != nil {
			return serial, fmt.Errorf("%s: %w", name, err)
		}
		s, iv, err := parseRow(rec, serial)
		if err != nil {
			return serial, fmt.Errorf("%s:%d: %w", name, line, err)
		}
		if seen[s] == nil {
			seen[s] = map[int64]Interval{}
		}
		if prev, ok := seen[s][iv.Start.Unix()]; ok {
			if prev.Minutes != iv.Minutes || prev.Wh != iv.Wh || prev.RegisterEndWh != iv.RegisterEndWh || !slices.Equal(prev.Flags, iv.Flags) {
				return serial, fmt.Errorf("%s:%d: %s at %s is stated twice with different values", name, line, s, iv.Start.Format(time.RFC3339))
			}
			continue // the same row exported twice is one interval
		}
		seen[s][iv.Start.Unix()] = iv
		f.data[s] = append(f.data[s], iv)
	}
}

// parseRow reads one row; under the meter_serial header the serial is put in A1's normal form, so one meter spelt
// two ways in an export is one series (A4 §5.5). What the door or the head would refuse for certain is refused here,
// by file and line, before anything is signed: a device code outside its form, an interval off its own grid, a flag
// outside the operator's three or stated twice. A negative `wh` is not refused here: it is a register that decreases,
// a fault of that hour alone, refused at the source by hour (runs).
func parseRow(rec []string, serial bool) (Series, Interval, error) {
	s := Series{Meter: strings.TrimSpace(rec[0]), Direction: strings.TrimSpace(rec[1])}
	col := "meter_id"
	if serial {
		s.Meter, col = normal.Serial(rec[0]), "meter_serial"
	}
	if s.Meter == "" {
		return Series{}, Interval{}, fmt.Errorf("%s is empty", col)
	}
	if !serial && !deviceCodeForm.MatchString(s.Meter) {
		return Series{}, Interval{}, fmt.Errorf("meter_id %q is not a device code: want upper-case letters and digits in "+
			"groups joined by single hyphens, as the signed head names it (A2 §3.1)", s.Meter)
	}
	if s.Direction != "EXPORT" && s.Direction != "IMPORT" {
		return Series{}, Interval{}, fmt.Errorf("direction %q: want EXPORT or IMPORT", s.Direction)
	}
	raw := strings.TrimSpace(rec[2])
	start, err := time.Parse(time.RFC3339, raw)
	if err != nil || !strings.HasSuffix(raw, "Z") || start.Nanosecond() != 0 {
		return Series{}, Interval{}, fmt.Errorf("interval_start %q: want RFC 3339 in UTC, whole seconds, ending Z", raw)
	}
	minutes, err := strconv.Atoi(strings.TrimSpace(rec[3]))
	if err != nil || minutes <= 0 || 60%minutes != 0 {
		return Series{}, Interval{}, fmt.Errorf("interval_minutes %q: want a divisor of 60", rec[3])
	}
	if step := time.Duration(minutes) * time.Minute; !start.Equal(start.Truncate(step)) {
		return Series{}, Interval{}, fmt.Errorf("interval_start %q is not on the %d-minute grid of its hour (A4 §5.3)", raw, minutes)
	}
	wh, err := strconv.ParseInt(strings.TrimSpace(rec[4]), 10, 64)
	if err != nil {
		return Series{}, Interval{}, fmt.Errorf("wh %q: want an integer", rec[4])
	}
	reg, err := strconv.ParseInt(strings.TrimSpace(rec[5]), 10, 64)
	if err != nil {
		return Series{}, Interval{}, fmt.Errorf("register_end_wh %q: want an integer", rec[5])
	}
	flags := []string{}
	if f := strings.TrimSpace(rec[6]); f != "" {
		flags = strings.Split(f, "|")
	}
	sort.Strings(flags)
	for i, f := range flags {
		if !batch.IsQualityFlag(f) {
			return Series{}, Interval{}, fmt.Errorf("flags %q: %q is not one of TAMPER_EVENT, CLOCK_DRIFT, ESTIMATED (A2 §3.1)", rec[6], f)
		}
		if i > 0 && flags[i-1] == f {
			return Series{}, Interval{}, fmt.Errorf("flags %q: %s is stated twice; each flag at most once (A2 §3.1)", rec[6], f)
		}
	}
	return s, Interval{Start: start.UTC(), Minutes: minutes, Wh: wh, RegisterEndWh: reg, Flags: flags}, nil
}

package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/CarboniBank/green-connector/batch"
)

// THE EXAMPLES IN examples/ ARE READ BY THE GATEWAY'S OWN READERS. docs/interchange-csv.md points a meter company at
// them as files that work, so each one is held here to what a run does with it: the CSV reader accepts it, a
// serial-keyed one maps through examples/device-map.csv with no serial refused, no hour is refused at the source, and
// every run the gateway would send passes the door's arithmetic. An example that stops parsing fails this test.

const examplesDir = "../../examples"

// exampleCase is one example file and what it must hold.
type exampleCase struct {
	file      string
	bySerial  bool
	series    int // the meter-and-direction series it states
	intervals int // every interval it states
	minutes   int // the interval length of every row
	flagged   int // the rows carrying a flag
}

var exampleCases = []exampleCase{
	{file: "hourly-by-serial.csv", bySerial: true, series: 2, intervals: 8, minutes: 60, flagged: 1},
	{file: "ten-minute-by-serial.csv", bySerial: true, series: 2, intervals: 12, minutes: 10},
	{file: "hourly-by-device-code.csv", series: 2, intervals: 6, minutes: 60},
}

func TestTheExamplesAreReadAsTheGatewayReadsThem(t *testing.T) {
	m, err := readDeviceMapFile(filepath.Join(examplesDir, "device-map.csv"))
	if err != nil {
		t.Fatalf("examples/device-map.csv: %v", err)
	}
	if len(m.bySerial) != 2 {
		t.Fatalf("examples/device-map.csv maps %d serials, want 2", len(m.bySerial))
	}
	listed, err := filepath.Glob(filepath.Join(examplesDir, "*.csv"))
	if err != nil {
		t.Fatal(err)
	}
	// Every CSV in examples/ is held here: one added without a case would be published untested.
	for _, path := range listed {
		name := filepath.Base(path)
		if name != "device-map.csv" && !slices.ContainsFunc(exampleCases, func(c exampleCase) bool { return c.file == name }) {
			t.Errorf("examples/%s has no case in exampleCases", name)
		}
	}
	for _, c := range exampleCases {
		t.Run(c.file, func(t *testing.T) {
			src, err := openFileSource(filepath.Join(examplesDir, c.file))
			if err != nil {
				t.Fatalf("the gateway's CSV reader refuses it: %v", err)
			}
			if src.KeyedBySerial() != c.bySerial {
				t.Fatalf("keyed by serial = %v, want %v", src.KeyedBySerial(), c.bySerial)
			}
			var s Source = src
			if c.bySerial {
				ms, err := mapSource(src, m)
				if err != nil {
					t.Fatalf("mapping through examples/device-map.csv: %v", err)
				}
				if len(ms.refused) > 0 {
					t.Fatalf("the device map refuses: %v", ms.refused)
				}
				s = ms
			}
			if got := len(s.Series()); got != c.series {
				t.Fatalf("%d series, want %d", got, c.series)
			}
			intervals, flagged := 0, 0
			for _, se := range s.Series() {
				ivs, err := s.Intervals(se, farFuture.AddDate(-9000, 0, 0), farFuture)
				if err != nil {
					t.Fatal(err)
				}
				rs, refused, reasons, err := sourceRuns(ivs)
				if err != nil {
					t.Fatal(err)
				}
				if len(refused) > 0 {
					t.Fatalf("%s: hours refused at the source: %v", se, reasons)
				}
				for _, r := range rs {
					first, last := r[0], r[len(r)-1]
					b := batch.Batch{OperatorID: "OP-EG-0000", DeviceID: se.Meter, Direction: se.Direction,
						IntervalMinutes: first.Minutes, PeriodStart: first.Start, PeriodEnd: last.End(),
						RegisterStartWh: first.RegisterEndWh - first.Wh, RegisterEndWh: last.RegisterEndWh,
						BatchSecret: "00000000000000000000000000000000000000000000000000000000000000ff"}
					for _, iv := range r {
						if iv.Minutes != c.minutes {
							t.Errorf("%s at %s: %d minutes, want %d", se, iv.Start, iv.Minutes, c.minutes)
						}
						if len(iv.Flags) > 0 {
							flagged++
						}
						b.Readings = append(b.Readings, batch.Reading{T: iv.Start, Wh: iv.Wh, Flags: iv.Flags})
					}
					intervals += len(r)
					if err := batch.Validate(b); err != nil {
						t.Errorf("%s %s: the door's arithmetic refuses the run: %v", se, first.Start, err)
					}
				}
			}
			if intervals != c.intervals || flagged != c.flagged {
				t.Errorf("%d intervals with %d flagged, want %d with %d", intervals, flagged, c.intervals, c.flagged)
			}
		})
	}
}

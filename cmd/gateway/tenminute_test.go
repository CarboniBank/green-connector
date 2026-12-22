package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/CarboniBank/green-connector/batch"
	"github.com/CarboniBank/green-verifier/head"
)

// A HEAD-END THAT EXPORTS TEN-MINUTE INTERVALS (A4 §5.3, §5.5). The door admits any interval that divides the hour, and
// a ten-minute export is six intervals an hour and 144 a UTC day. These tests hold the reference gateway to that
// length from the export file to the signed head: the file source under both headers, the day's one batch, the
// hourly split, a gap, and the pinned bodies a door is fed.

// tenMinuteWh is the energy of the i-th ten-minute interval of a test day: no two neighbours alike, so a reading out
// of place shows in a total.
func tenMinuteWh(i int) int64 { return 1000 + 7*int64(i%13) }

// tenMinuteRows is n ten-minute intervals of one series from `from`, the register starting at reg: one CSV row
// apiece, under whichever header the caller writes. An index in skip is left out — an interval the head-end does not
// hold — and an index in flags carries that flag set.
func tenMinuteRows(meter, direction string, from time.Time, n int, reg int64, skip map[int]bool, flags map[int]string) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		reg += tenMinuteWh(i)
		if skip[i] {
			continue
		}
		fmt.Fprintf(&b, "%s,%s,%s,10,%d,%d,%s\n", meter, direction,
			from.Add(time.Duration(i)*10*time.Minute).Format(time.RFC3339), tenMinuteWh(i), reg, flags[i])
	}
	return b.String()
}

// capture makes the rig's door keep every batch it verified, in order. The door has by then decoded the body, run the
// submission's arithmetic, verified the operator's signature over the head and held the head to the readings.
func (r *rig) capture(refuse func(batch.Batch) string) *[]batch.Batch {
	var got []batch.Batch
	r.door.judge = func(b batch.Batch) string {
		got = append(got, b)
		if refuse != nil {
			return refuse(b)
		}
		return ""
	}
	return &got
}

// hourLeaves is a batch's hourly leaves as the head commits to them: each hour, its Wh and its marked positions.
func hourLeaves(t *testing.T, b batch.Batch) (hours []time.Time, wh []int64, marks [][]int) {
	t.Helper()
	leaves, err := head.Leaves(b.SaltBatch(head.KindRead), b.Intervals(), b.BatchSecret)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range leaves {
		h, w, m, _, err := head.ParseLeaf(l)
		if err != nil {
			t.Fatal(err)
		}
		hours, wh, marks = append(hours, h), append(wh, w), append(marks, m)
	}
	return hours, wh, marks
}

// A TEN-MINUTE DAY IS ONE BATCH OF 144 INTERVALS, UNDER EITHER HEADER (A4 §5.5). The same day read from a file keyed
// by device code and from one keyed by serial, mapped before signing, is the same submission: 144 readings on the
// ten-minute grid, the register from the first interval's start to the last interval's end, and a head of 24 hourly
// leaves whose every hour sums its six intervals.
func TestATenMinuteDayIsOneBatchOf144UnderEitherHeader(t *testing.T) {
	const reg0 = int64(900000)
	var total int64
	for i := 0; i < 144; i++ {
		total += tenMinuteWh(i)
	}
	retry := map[string]string{}
	for _, c := range []struct {
		name, header, meter string
		serial              bool
	}{
		{"meter_id", fileHeader, "EG-0005-F01-M01", false},
		{"meter_serial", fileSerialHeader, " sn-10m-1 ", true},
	} {
		r := newRig(t)
		r.env = map[string]string{}
		dir := r.writeExport("day.csv", c.header, tenMinuteRows(c.meter, "EXPORT", day4, 144, reg0, nil, nil))
		args := []string{"-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "6h"}
		if c.serial {
			r.mapPages = []string{mapBody("", mapRowJSON("EG-0005-F01-M01", "SN-10M-1", "EXPORT", "2026-11-01T00:00:00Z"))}
			args = append(args, "-device-map-url", mapURL)
		}
		got := r.capture(nil)
		// The day is whole, so it goes at its end plus 30 s, long before the settle time.
		r.now = day4.Add(24*time.Hour + time.Minute)
		if code, err := r.run(args...); code != exitOK || err != nil {
			t.Fatalf("%s: answered %d %v\n%s", c.name, code, err, r.log.String())
		}
		if len(*got) != 1 {
			t.Fatalf("%s: the door saw %d batch(es), want the day as one: %v", c.name, len(*got), r.door.periods)
		}
		b := (*got)[0]
		if b.DeviceID != "EG-0005-F01-M01" || b.IntervalMinutes != 10 || len(b.Readings) != 144 ||
			!b.PeriodStart.Equal(day4) || !b.PeriodEnd.Equal(day4.Add(24*time.Hour)) ||
			b.RegisterStartWh != reg0 || b.RegisterEndWh != reg0+total {
			t.Fatalf("%s: the batch is %s %d-minute, %d readings, %s..%s, register %d..%d", c.name, b.DeviceID,
				b.IntervalMinutes, len(b.Readings), b.PeriodStart, b.PeriodEnd, b.RegisterStartWh, b.RegisterEndWh)
		}
		for i, rd := range b.Readings {
			if !rd.T.Equal(day4.Add(time.Duration(i)*10*time.Minute)) || rd.Wh != tenMinuteWh(i) {
				t.Fatalf("%s: reading %d is %s %d Wh", c.name, i, rd.T, rd.Wh)
			}
		}
		h, err := batch.BuildHead(b, head.KindRead, "testnet")
		if err != nil {
			t.Fatal(err)
		}
		if h.IntervalMinutes != 10 || h.RecordCount != 144 || h.HourCount != 24 || h.TotalWh != total {
			t.Fatalf("%s: the head states %d-minute, %d records, %d hours, %d Wh", c.name, h.IntervalMinutes,
				h.RecordCount, h.HourCount, h.TotalWh)
		}
		hours, wh, marks := hourLeaves(t, b)
		for k := range hours {
			var want int64
			for i := 6 * k; i < 6*k+6; i++ {
				want += tenMinuteWh(i)
			}
			if !hours[k].Equal(day4.Add(time.Duration(k)*time.Hour)) || wh[k] != want || len(marks[k]) != 0 {
				t.Fatalf("%s: leaf %d is %s %d Wh marks %v, want its six intervals' %d Wh", c.name, k, hours[k], wh[k], marks[k], want)
			}
		}
		j := r.journal()
		if len(j) != 1 || j[0].IntervalMinutes != 10 || j[0].Readings != 144 || j[0].TotalWh != total || j[0].Outcome != outcomeHeld {
			t.Fatalf("%s: the journal holds %+v", c.name, j)
		}
		if c.serial && j[0].MeterSerial != "SN-10M-1" {
			t.Fatalf("the serial-keyed day journals serial %q", j[0].MeterSerial)
		}
		rh, err := batch.RetryHash(b)
		if err != nil {
			t.Fatal(err)
		}
		retry[c.name] = rh
	}
	// The two files state the same readings of the same device, so the door would answer the second with the first.
	if retry["meter_id"] != retry["meter_serial"] {
		t.Fatalf("the two headers' days have different retry identities: %v", retry)
	}
}

// A TEN-MINUTE DAY REFUSED ON AN INTERVAL CODE IS SPLIT INTO HOURS OF SIX (A4 §5.5). Each hour goes as its own batch
// of six readings, the hours tile the day, each batch's register starts where the one before it ended, and each
// hour's one leaf carries the Wh the refused day's leaf for that hour carried.
func TestATenMinuteDaySplitsIntoHoursOfSix(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	flags := map[int]string{61: "ESTIMATED", 100: "CLOCK_DRIFT|TAMPER_EVENT"} // 10:10, and 16:40
	dir := r.writeExport("day.csv", fileHeader, tenMinuteRows("EG-0005-F01-M01", "EXPORT", day4, 144, 900000, nil, flags))
	got := r.capture(func(b batch.Batch) string {
		if b.PeriodEnd.Sub(b.PeriodStart) > time.Hour {
			return "READING_CONFLICT"
		}
		return ""
	})
	r.now = day4.Add(24*time.Hour + time.Minute)
	code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "6h")
	if code != exitOK || err != nil {
		t.Fatalf("answered %d %v\n%s", code, err, r.log.String())
	}
	if len(*got) != 25 {
		t.Fatalf("the door saw %d batches, want the day and then its 24 hours", len(*got))
	}
	day, hours := (*got)[0], (*got)[1:]
	_, dayWh, dayMarks := hourLeaves(t, day)
	reg := day.RegisterStartWh
	for k, b := range hours {
		start := day4.Add(time.Duration(k) * time.Hour)
		if !b.PeriodStart.Equal(start) || !b.PeriodEnd.Equal(start.Add(time.Hour)) || b.IntervalMinutes != 10 || len(b.Readings) != 6 {
			t.Fatalf("hour %d went as %s..%s, %d readings at %d minutes", k, b.PeriodStart, b.PeriodEnd, len(b.Readings), b.IntervalMinutes)
		}
		if b.RegisterStartWh != reg {
			t.Fatalf("hour %d starts its register at %d; the hour before ended at %d", k, b.RegisterStartWh, reg)
		}
		reg = b.RegisterEndWh
		hs, wh, marks := hourLeaves(t, b)
		if len(hs) != 1 || !hs[0].Equal(start) || wh[0] != dayWh[k] || fmt.Sprint(marks[0]) != fmt.Sprint(dayMarks[k]) {
			t.Fatalf("hour %d's leaf is %v %v %v; the day's leaf for it carried %d Wh, marks %v", k, hs, wh, marks, dayWh[k], dayMarks[k])
		}
	}
	if reg != day.RegisterEndWh {
		t.Fatalf("the hours end the register at %d; the day ended it at %d", reg, day.RegisterEndWh)
	}
	// The marks are positions in sixths of the hour: 10:10 is position 1 of hour 10, 16:40 position 4 of hour 16.
	if fmt.Sprint(dayMarks[10]) != "[1]" || fmt.Sprint(dayMarks[16]) != "[4]" {
		t.Fatalf("the day marks hour 10 at %v and hour 16 at %v, want [1] and [4]", dayMarks[10], dayMarks[16])
	}
	j := r.journal()
	if len(j) != 25 || !j[0].Split {
		t.Fatalf("the journal holds %d entries, the first %+v", len(j), j[0])
	}
	for _, e := range j[1:] {
		if e.Outcome != outcomeHeld || e.Readings != 6 || e.IntervalMinutes != 10 {
			t.Fatalf("an hour journalled %+v", e)
		}
	}
}

// A TEN-MINUTE GAP IS NEVER FILLED (A4 §5.5, 00 §5.3). A day missing its 10:20 interval goes, once it has settled, as
// the two runs around the gap; the hour the gap falls in is stated by both, each leaf carrying only the intervals its
// batch holds, at their positions in the hour. When the interval arrives it is sent alone, and the three batches
// together state the day's 144 intervals once each.
func TestATenMinuteGapSendsTheRunsAroundItAndThenTheIntervalAlone(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	const missing = 62                       // 10:20
	flags := map[int]string{64: "ESTIMATED"} // 10:40, position 4 of its hour
	dir := r.writeExport("day.csv", fileHeader,
		tenMinuteRows("EG-0005-F01-M01", "EXPORT", day4, 144, 900000, map[int]bool{missing: true}, flags))
	got := r.capture(nil)
	args := []string{"-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "6h"}
	// The day is not whole: nothing goes until its settle time has passed.
	r.now = day4.Add(24*time.Hour + time.Hour)
	if code, err := r.run(args...); code != exitOK || err != nil || r.door.posts != 0 {
		t.Fatalf("before the settle time: %d %v and %d post(s), want nothing sent", code, err, r.door.posts)
	}
	r.now = day4.Add(24*time.Hour + 6*time.Hour + time.Minute)
	if code, err := r.run(args...); code != exitOK || err != nil {
		t.Fatalf("answered %d %v\n%s", code, err, r.log.String())
	}
	if want := "EG-0005-F01-M01/EXPORT 00:00..10:20,EG-0005-F01-M01/EXPORT 10:30..00:00"; strings.Join(r.door.periods, ",") != want {
		t.Fatalf("the door saw %s, want %s", strings.Join(r.door.periods, ","), want)
	}
	first, second := (*got)[0], (*got)[1]
	if len(first.Readings) != 62 || len(second.Readings) != 81 {
		t.Fatalf("the runs carry %d and %d readings, want 62 and 81", len(first.Readings), len(second.Readings))
	}
	h1, wh1, _ := hourLeaves(t, first)
	h2, wh2, m2 := hourLeaves(t, second)
	ten := day4.Add(10 * time.Hour)
	if len(h1) != 11 || !h1[10].Equal(ten) || wh1[10] != tenMinuteWh(60)+tenMinuteWh(61) {
		t.Fatalf("the first run states %d hours, the last %s with %d Wh — want hour 10's first two intervals", len(h1), h1[len(h1)-1], wh1[len(wh1)-1])
	}
	if len(h2) != 14 || !h2[0].Equal(ten) || wh2[0] != tenMinuteWh(63)+tenMinuteWh(64)+tenMinuteWh(65) || fmt.Sprint(m2[0]) != "[4]" {
		t.Fatalf("the second run states %d hours, the first %s with %d Wh marks %v — want hour 10's last three, marked at 4", len(h2), h2[0], wh2[0], m2[0])
	}
	if first.RegisterEndWh+tenMinuteWh(missing) != second.RegisterStartWh {
		t.Fatalf("the registers around the gap are %d and %d; the missing interval's %d Wh lies between", first.RegisterEndWh,
			second.RegisterStartWh, tenMinuteWh(missing))
	}
	// The interval arrives in a later export.
	var regAt int64 = 900000
	for i := 0; i <= missing; i++ {
		regAt += tenMinuteWh(i)
	}
	r.writeExport("late.csv", fileHeader, fmt.Sprintf("EG-0005-F01-M01,EXPORT,%s,10,%d,%d,\n",
		day4.Add(missing*10*time.Minute).Format(time.RFC3339), tenMinuteWh(missing), regAt))
	r.door.periods = nil
	if code, err := r.run(args...); code != exitOK || err != nil {
		t.Fatalf("the later run answered %d %v\n%s", code, err, r.log.String())
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 10:20..10:30" {
		t.Fatalf("the later run sent %s, want the arrived interval alone", got)
	}
	third := (*got)[2]
	if third.RegisterStartWh != first.RegisterEndWh || third.RegisterEndWh != second.RegisterStartWh {
		t.Fatalf("the arrived interval's register is %d..%d, want the gap's %d..%d", third.RegisterStartWh, third.RegisterEndWh,
			first.RegisterEndWh, second.RegisterStartWh)
	}
	seen := map[int64]int{}
	for _, b := range *got {
		for _, rd := range b.Readings {
			seen[rd.T.Unix()]++
		}
	}
	if len(seen) != 144 {
		t.Fatalf("the three batches state %d distinct intervals, want the day's 144", len(seen))
	}
	for at, n := range seen {
		if n != 1 {
			t.Fatalf("the interval at %s is stated %d times", time.Unix(at, 0).UTC(), n)
		}
	}
}

// AN EXPORT OFF THE TEN-MINUTE GRID IS REFUSED AT THE SOURCE (A4 §5.5): a row that says ten minutes and starts at
// :05, and a length that does not divide the hour, each before anything is signed. Two lengths inside one hour are
// the door's to judge against what it holds (A4 §5.3), not the source's.
func TestATenMinuteRowOffItsGridRefusesTheSource(t *testing.T) {
	for name, row := range map[string]string{
		"off the grid":  "EG-0005-F01-M01,EXPORT,2026-11-04T00:05:00Z,10,1000,901000,\n",
		"not a divisor": "EG-0005-F01-M01,EXPORT,2026-11-04T00:00:00Z,7,1000,901000,\n",
	} {
		r := newRig(t)
		r.env = map[string]string{}
		dir := r.writeExport("bad.csv", fileHeader, row)
		r.now = day4.Add(25 * time.Hour)
		code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "1h")
		if r.door.posts != 0 {
			t.Errorf("%s: %d batch(es) reached the door", name, r.door.posts)
		}
		if code == exitOK || err == nil {
			t.Errorf("%s: the run answered %d %v, want a refusal", name, code, err)
		}
	}
}

// goldenTenMinuteExport is the fixed ten-minute input: one meter's whole UTC day, two of its intervals flagged, and
// another meter's single hour, in Carboni's interchange CSV.
var goldenTenMinuteExport = fileHeader + "\n" +
	tenMinuteRows("EG-0005-F01-M01", "EXPORT", day4, 144, 900000, nil, map[int]string{61: "ESTIMATED", 100: "CLOCK_DRIFT|TAMPER_EVENT"}) +
	tenMinuteRows("EG-0007-F01-M01", "IMPORT", day4.Add(10*time.Hour), 6, 2000000000, nil, nil)

// THE TEN-MINUTE BODIES ARE PINNED (A2 §3.1, A4 §5.1). From that export, the fixture operator's key and fixed batch
// secrets, a daily gateway posts exactly the two bodies under fixtures/bodies-ten-minute: a day of 144 intervals under
// a head of 24 hourly leaves, and an hour of six under a head of one. The registry's tests feed the same files to its
// door. `go test ./cmd/gateway -run 'Golden' -update` rewrites them, and the diff is the review.
func TestTheTenMinuteGoldenBodies(t *testing.T) {
	bodies := pinBodies(t, "bodies-ten-minute", goldenTenMinuteExport, day4.Add(24*time.Hour+6*time.Hour+time.Minute),
		[]string{"export-day-144-flagged.json", "import-1000-hour-of-six.json"}, "-period", "day", "-settle", "6h")
	for i, want := range []struct{ records, hours int }{{144, 24}, {6, 1}} {
		b, h, _, err := decodeBody(bodies[i])
		if err != nil {
			t.Fatal(err)
		}
		if b.IntervalMinutes != 10 || h.IntervalMinutes != 10 || len(b.Readings) != want.records ||
			h.RecordCount != want.records || h.HourCount != want.hours {
			t.Errorf("body %d: %d-minute, %d readings, the head %d records in %d hours — want %d in %d at ten minutes", i,
				b.IntervalMinutes, len(b.Readings), h.RecordCount, h.HourCount, want.records, want.hours)
		}
		// The head as sent is the head the readings state, member for member.
		built, err := batch.BuildHead(b, head.KindRead, "testnet")
		if err != nil || built != h {
			t.Errorf("body %d: the head recomputed from the readings is not the head sent (%v)\n got %+v\nwant %+v", i, err, built, h)
		}
	}
}

// TWO METERS OF ONE EXPORT MAY RUN AT DIFFERENT LENGTHS (A4 §5.3: one interval length per device, direction and UTC
// hour — not per file). A head-end's day file holding one meter at ten minutes and another at fifteen is two
// submissions, each whole at its own length: 144 readings and 96, each with its own register.
func TestOneExportHoldsATenMinuteMeterAndAFifteenMinuteOne(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	var b strings.Builder
	b.WriteString(tenMinuteRows("sn-10m-1", "EXPORT", day4, 144, 900000, nil, nil))
	reg := int64(40000)
	for i := 0; i < 96; i++ {
		reg += 1500
		fmt.Fprintf(&b, "SN-15M-2,EXPORT,%s,15,1500,%d,\n", day4.Add(time.Duration(i)*15*time.Minute).Format(time.RFC3339), reg)
	}
	dir := r.writeExport("day.csv", fileSerialHeader, b.String())
	r.mapPages = []string{mapBody("",
		mapRowJSON("EG-0005-F01-M01", "SN-10M-1", "EXPORT", "2026-11-01T00:00:00Z"),
		mapRowJSON("EG-0005-F02-M01", "SN-15M-2", "EXPORT", "2026-11-01T00:00:00Z"))}
	got := r.capture(nil)
	r.now = day4.Add(24*time.Hour + time.Minute)
	if code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-period", "day", "-settle", "6h",
		"-device-map-url", mapURL); code != exitOK || err != nil {
		t.Fatalf("answered %d %v\n%s", code, err, r.log.String())
	}
	if len(*got) != 2 {
		t.Fatalf("the door saw %d batch(es), want one a meter: %v", len(*got), r.door.periods)
	}
	want := map[string][3]int64{"EG-0005-F01-M01": {10, 144, 900000}, "EG-0005-F02-M01": {15, 96, 40000}}
	for _, g := range *got {
		w, ok := want[g.DeviceID]
		if !ok {
			t.Fatalf("a batch for %s, which the export does not hold", g.DeviceID)
		}
		delete(want, g.DeviceID)
		if int64(g.IntervalMinutes) != w[0] || int64(len(g.Readings)) != w[1] || g.RegisterStartWh != w[2] ||
			!g.PeriodStart.Equal(day4) || !g.PeriodEnd.Equal(day4.Add(24*time.Hour)) {
			t.Fatalf("%s went at %d minutes with %d readings from register %d over %s..%s, want %d minutes, %d readings from %d over the day",
				g.DeviceID, g.IntervalMinutes, len(g.Readings), g.RegisterStartWh, g.PeriodStart, g.PeriodEnd, w[0], w[1], w[2])
		}
		hours, wh, _ := hourLeaves(t, g)
		if len(hours) != 24 {
			t.Fatalf("%s: the head has %d hourly leaves, want 24", g.DeviceID, len(hours))
		}
		if g.DeviceID == "EG-0005-F02-M01" {
			for h, v := range wh {
				if v != 6000 {
					t.Fatalf("the fifteen-minute meter's hour %d sums %d Wh, want its four intervals' 6000", h, v)
				}
			}
		}
	}
}

package main

import (
	"fmt"
	"sort"
	"time"
)

// Series is one meter's readings in one direction: the unit the door takes a submission for (A4 §5.1).
type Series struct {
	Meter     string
	Direction string
}

func (s Series) String() string { return s.Meter + "/" + s.Direction }

// Interval is one interval as a source holds it: its start (UTC), its length, its energy, the meter's cumulative
// register at its END, and the operator's flags. The register is the SOURCE's, never derived here: A4 §5.1's register
// pair is the meter's own counter, and a gateway that computed it from the energies would make the conservation check
// prove the gateway's arithmetic rather than the meter's.
type Interval struct {
	Start         time.Time
	Minutes       int
	Wh            int64
	RegisterEndWh int64
	Flags         []string
}

// End is the instant after the interval.
func (iv Interval) End() time.Time { return iv.Start.Add(time.Duration(iv.Minutes) * time.Minute) }

// Source is where the gateway reads interval readings: Carboni's interchange CSV, an export profile, or the demo's
// simulator.
type Source interface {
	// Name is the source as configuration names it (`file`, `simulator`, or an export profile's name).
	Name() string
	// Series is every meter and direction the source holds, in a stable order.
	Series() []Series
	// First is the earliest interval start the source can hold for s; false when it holds none. An error is the
	// source's failure to read, never "none": a run that took it for an empty source would skip the series silently.
	First(s Series) (time.Time, bool, error)
	// Intervals is every interval the source holds for s whose start is in [from, to), sorted by start. An interval
	// the source does not hold is absent — never synthesised (00 §5.3's gap policy).
	Intervals(s Series, from, to time.Time) ([]Interval, error)
}

// serialKeyed is a source whose series name each meter by its serial, not by its device code: the `file` source read
// under the `meter_serial` header, and every export profile. Its series pass through the device map before anything
// is signed (A4 §5.5, decision-log E350); a source keyed by device code needs no map.
type serialKeyed interface {
	KeyedBySerial() bool
}

func isSerialKeyed(src Source) bool {
	k, ok := src.(serialKeyed)
	return ok && k.KeyedBySerial()
}

// runs splits a period's intervals into the contiguous runs a batch can carry: each next interval starts where the
// previous ends, at the same length, and the register advances by exactly its energy. A missing interval ends a run —
// the gap is sent as a gap, never filled. A register that does not advance by the energy between two adjacent
// intervals is the source's fault, refused here: sent, the door would refuse it REGISTER_MISMATCH, and split, the
// two halves would carry a counter the meter never read. So is an interval whose energy is negative, wherever it
// stands in a run: it is a register that decreases (A4 §5.3), which no head can state.
func runs(ivs []Interval) ([][]Interval, error) {
	sort.SliceStable(ivs, func(i, j int) bool { return ivs[i].Start.Before(ivs[j].Start) })
	var out [][]Interval
	var cur []Interval
	for _, iv := range ivs {
		if iv.Wh < 0 {
			return nil, &registerFault{at: iv.Start, msg: fmt.Sprintf("the interval at %s states %d Wh: the register "+
				"decreases over it", iv.Start.Format(time.RFC3339), iv.Wh)}
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			if iv.Start.Equal(prev.End()) && iv.Minutes == prev.Minutes {
				if iv.RegisterEndWh != prev.RegisterEndWh+iv.Wh {
					return nil, &registerFault{at: iv.Start, msg: fmt.Sprintf("the register reads %d at %s's end, %d at "+
						"%s's: it does not advance by the interval's %d Wh", prev.RegisterEndWh, prev.Start.Format(time.RFC3339),
						iv.RegisterEndWh, iv.Start.Format(time.RFC3339), iv.Wh)}
				}
				cur = append(cur, iv)
				continue
			}
			out = append(out, cur)
		}
		cur = []Interval{iv}
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out, nil
}

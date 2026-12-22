package batch

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/CarboniBank/green-connector/fixtures"
)

// THE PUBLISHED VECTOR FILE IS A2 §3.1's VECTOR. fixtures/vectors/readings.json is what another implementation's tests
// read — the registry's hold it to A2 §3.1's text — so it is held here to the fixture every test of this package
// builds from: the same batch, the same canonical bytes, the same length and the same hash.
func TestTheVectorFileIsTheGoldenVector(t *testing.T) {
	raw, err := fixtures.FS.ReadFile("vectors/readings.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Batch struct {
			OperatorID      string `json:"operator_id"`
			DeviceID        string `json:"device_id"`
			Direction       string `json:"direction"`
			IntervalMinutes int    `json:"interval_minutes"`
			PeriodStart     string `json:"period_start"`
			PeriodEnd       string `json:"period_end"`
			RegisterStartWh int64  `json:"register_start_wh"`
			RegisterEndWh   int64  `json:"register_end_wh"`
			BatchSecret     string `json:"batch_secret"`
			Readings        []struct {
				T     string   `json:"t"`
				Wh    int64    `json:"wh"`
				Flags []string `json:"flags"`
			} `json:"readings"`
		} `json:"batch"`
		Canonical    string `json:"canonical"`
		Bytes        int    `json:"bytes"`
		ReadingsHash string `json:"readings_hash"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	got := Batch{OperatorID: f.Batch.OperatorID, DeviceID: f.Batch.DeviceID, Direction: f.Batch.Direction,
		IntervalMinutes: f.Batch.IntervalMinutes, PeriodStart: ts(t, f.Batch.PeriodStart), PeriodEnd: ts(t, f.Batch.PeriodEnd),
		RegisterStartWh: f.Batch.RegisterStartWh, RegisterEndWh: f.Batch.RegisterEndWh, BatchSecret: f.Batch.BatchSecret}
	for _, r := range f.Batch.Readings {
		got.Readings = append(got.Readings, Reading{T: ts(t, r.T), Wh: r.Wh, Flags: r.Flags})
	}
	if want := goldenBatch(t); !reflect.DeepEqual(got, want) {
		t.Errorf("the file's batch is not the golden batch:\n got %+v\nwant %+v", got, want)
	}
	if f.Canonical != goldenCanonical || f.Bytes != goldenBytes || f.ReadingsHash != goldenHash {
		t.Errorf("the file states canonical %q (%d bytes, %s); the golden vector is %q (%d bytes, %s)",
			f.Canonical, f.Bytes, f.ReadingsHash, goldenCanonical, goldenBytes, goldenHash)
	}
	// And the code reproduces the file from the file's own batch.
	doc, err := ReadingsDocument(got)
	if err != nil || string(doc) != f.Canonical || len(doc) != f.Bytes {
		t.Errorf("ReadingsDocument(file's batch) = %s (%v)", doc, err)
	}
	if h, err := ReadingsHash(got); err != nil || h != f.ReadingsHash {
		t.Errorf("ReadingsHash(file's batch) = %s (%v)", h, err)
	}
}

package window

import (
	"errors"
	"strings"
	"testing"
)

// THE WINDOW IS AN INTEGER OF AT LEAST ONE DAY, OR THE RUN SENDS NOTHING (A4 §5.5): each shape a rule set could state it
// in that is not that integer is refused by name.
func TestTheWindowIsAnIntegerOfAtLeastOneDay(t *testing.T) {
	if d, err := Days([]byte(`{"late_issuance_window_days":30,"expiry_months":12}`)); err != nil || d != 30 {
		t.Fatalf("30 days: %d %v", d, err)
	}
	if d, err := Days([]byte(`{"late_issuance_window_days":1}`)); err != nil || d != 1 {
		t.Fatalf("1 day: %d %v", d, err)
	}
	for name, raw := range map[string]string{
		"absent": `{"expiry_months":12}`, "null": `{"late_issuance_window_days":null}`,
		"a string": `{"late_issuance_window_days":"30"}`, "a fraction": `{"late_issuance_window_days":30.5}`,
		"an exponent": `{"late_issuance_window_days":3e1}`, "zero": `{"late_issuance_window_days":0}`,
		"negative": `{"late_issuance_window_days":-1}`, "past a duration": `{"late_issuance_window_days":106752}`,
		"an object": `{"late_issuance_window_days":{}}`, "an array body": `[]`, "not JSON": `{`, "null body": `null`,
	} {
		if d, err := Days([]byte(raw)); !errors.Is(err, ErrInvalid) || d != 0 {
			t.Errorf("%s: %d %v — want ErrInvalid", name, d, err)
		} else if name != "an array body" && name != "not JSON" && name != "null body" && !strings.Contains(err.Error(), Key) {
			t.Errorf("%s: %v — the refusal does not name the parameter", name, err)
		}
	}
	if d, err := Days([]byte(`{"late_issuance_window_days":106751}`)); err != nil || d != 106751 {
		t.Errorf("the largest window a duration holds: %d %v", d, err)
	}
}

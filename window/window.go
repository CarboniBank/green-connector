// Package window reads the one scheme parameter a gateway needs from the registry's public scheme read:
// `late_issuance_window_days`, how late a backfilled reading may still be accepted and issue (BR-DEV-04).
//
// The gateway is never configured with it. It reads it at the start of every run from GET /v1/public/schemes
// (A4 §4.5, §5.5), so it backfills exactly as far as the door accepts.
package window

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Key is the parameter's name in a policy version's `params`.
const Key = "late_issuance_window_days"

// ErrInvalid reports params that do not state the window as an integer of at least one day.
var ErrInvalid = errors.New("the scheme params do not state a parameter the code reads")

// maxDays is the most days a time.Duration holds; a window beyond it would wrap negative.
const maxDays = int64(1<<63-1) / int64(24*time.Hour)

// Days is the window in days: a JSON integer — never a string, a fraction or an exponent — of at least 1. A window
// of none would refuse every reading at the door.
func Days(params []byte) (int, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(params, &obj); err != nil || obj == nil {
		return 0, fmt.Errorf("%w: params is not a JSON object", ErrInvalid)
	}
	v, ok := obj[Key]
	if !ok || string(v) == "null" {
		return 0, fmt.Errorf("%w: %s is absent", ErrInvalid, Key)
	}
	var n int64
	if err := json.Unmarshal(v, &n); err != nil || n < 1 || n > maxDays {
		return 0, fmt.Errorf("%w: %s must be an integer in [%d, %d], got %s", ErrInvalid, Key, 1, maxDays, v)
	}
	return int(n), nil
}

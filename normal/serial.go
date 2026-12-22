package normal

import (
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Serial puts a meter serial in A1's one normal form: NFC, surrounding whitespace removed, ASCII letters
// upper-cased (A1 `devices.enrollment_path`, `chk_dev_serial_normal`, `chk_mf_serial_normal`). It is the one function
// every writer of a stored serial and every comparison against one applies — the registration before it stores
// (A4 §4.4), the fleet load, and a gateway before it looks a head-end's serial up in the device map (A4 §5.5) — so a
// serial typed `sn-123` and one exported as ` SN-123` name the same meter everywhere.
//
// ONLY ASCII LETTERS ARE UPPER-CASED. A manufacturer's serial outside ASCII is left as typed: a Unicode case mapping
// depends on the language (`ı`, `İ`) and is not reversible, so it would merge serials a manufacturer printed apart. The
// CHECK mirrors this by refusing `[a-z]` and nothing wider. NFC is applied again after the case change, so the result
// is NFC whatever a combining mark followed.
//
// A serial that is only whitespace normalises to the empty string, which the registration refuses as blank.
func Serial(s string) string {
	s = strings.TrimSpace(norm.NFC.String(s))
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return norm.NFC.String(string(b))
}

package batch

import (
	"strings"
	"testing"
)

// A2 §3.1 pins JCS (RFC 8785) precisely so that string escaping is not left for each
// operator's stack to guess: "the failure mode is an opaque signature mismatch on a batch
// that is otherwise perfectly good."
func TestJSONString_EscapesPerJCS(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", `EG-0001-F01-M01`, `"EG-0001-F01-M01"`},
		{"quote", `a"b`, `"a\"b"`},
		{"backslash", `a\b`, `"a\\b"`},
		{"backspace", "a\bb", `"a\bb"`},
		{"tab", "a\tb", `"a\tb"`},
		{"newline", "a\nb", `"a\nb"`},
		{"formfeed", "a\fb", `"a\fb"`},
		{"carriage return", "a\rb", `"a\rb"`},
		// Every other control character takes the \u form, lower-case hex.
		{"other control", "a\x01b", `"a\u0001b"`},
		{"unit separator", "a\x1fb", `"a\u001fb"`},
		// JCS does NOT escape the solidus. Escaping it would give one string two valid
		// encodings, which is the whole thing a canonical form exists to prevent.
		{"solidus", `a/b`, `"a/b"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := jsonString(c.in)
			if err != nil {
				t.Fatalf("jsonString(%q): unexpected error: %v", c.in, err)
			}
			if got != c.want {
				t.Errorf("jsonString(%q) = %s, want %s", c.in, got, c.want)
			}
		})
	}
}

// JCS requires Unicode NFC. Normalization is not implemented here, so a string that could
// carry a non-NFC form is REFUSED rather than serialized. Emitting bytes that may not be
// normalized would produce a hash the operator cannot reproduce, and they would learn about
// it as an unexplained BATCH_SIGNATURE_INVALID with nothing to point at.
//
// Nothing in this payload has a string domain wider than ASCII — operator_id and device_id
// are pinned identifier formats (A1 §3), direction and flags are closed enums — so refusing
// here rejects malformed input rather than legitimate data. If a member ever admits real
// text, this is the one place that has to change, and it fails loudly until it does.
func TestJSONString_RefusesNonASCIIRatherThanSkipNFC(t *testing.T) {
	for _, in := range []string{"café", "OP-EG-Ø007", "日本"} {
		got, err := jsonString(in)
		if err == nil {
			t.Errorf("jsonString(%q) = %s with no error; non-ASCII must be refused while NFC is unimplemented", in, got)
			continue
		}
		if !strings.Contains(err.Error(), "NFC") {
			t.Errorf("jsonString(%q) error %q does not name NFC as the unimplemented rule", in, err)
		}
	}
}

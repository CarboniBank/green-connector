package batch

import (
	"fmt"
	"strings"
)

// jsonString renders s as a JSON string literal under JCS (RFC 8785).
//
// JCS is pinned by A2 §3.1 rather than a prose rule precisely because escaping, number
// format and normalization are where independent implementations silently diverge: "the
// failure mode is an opaque signature mismatch on a batch that is otherwise perfectly good."
//
// UNICODE NFC IS NOT IMPLEMENTED, AND THIS FAILS CLOSED BECAUSE OF IT. JCS requires strings
// to be NFC-normalized. Normalizing needs a Unicode database (golang.org/x/text/unicode/norm),
// which would be this module's first dependency — and every string member of this payload has
// a domain narrower than ASCII: operator_id and device_id are pinned identifier formats
// (A1 §3), direction and flags are closed enums. So a non-ASCII byte here is malformed input,
// not text needing normalization, and it is refused rather than serialized. Serializing it
// would emit bytes that may not be normalized, producing a hash the operator cannot
// reproduce — surfacing to them as BATCH_SIGNATURE_INVALID with nothing to point at, which
// is the exact failure A2 §3.1 publishes a golden vector to prevent.
//
// If a member ever admits real text, this is the one function that must change, and until it
// does it fails loudly rather than guessing.
func jsonString(s string) (string, error) {
	var sb strings.Builder
	sb.Grow(len(s) + 2)
	sb.WriteByte('"')

	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 0x80:
			return "", fmt.Errorf("non-ASCII byte 0x%02x at offset %d: JCS requires Unicode NFC, "+
				"which is not implemented here; this payload's string members are ASCII by "+
				"specification (A1 §3 identifier formats, closed enums)", c, i)
		case c == '"':
			sb.WriteString(`\"`)
		case c == '\\':
			sb.WriteString(`\\`)
		case c == '\b':
			sb.WriteString(`\b`)
		case c == '\t':
			sb.WriteString(`\t`)
		case c == '\n':
			sb.WriteString(`\n`)
		case c == '\f':
			sb.WriteString(`\f`)
		case c == '\r':
			sb.WriteString(`\r`)
		case c < 0x20:
			// RFC 8785 takes the ECMAScript form for the remaining control characters:
			// \u followed by four lower-case hex digits.
			fmt.Fprintf(&sb, `\u%04x`, c)
		default:
			// The solidus is deliberately NOT escaped. Escaping it is legal JSON but gives
			// one string two encodings, which is what a canonical form exists to prevent.
			sb.WriteByte(c)
		}
	}

	sb.WriteByte('"')
	return sb.String(), nil
}

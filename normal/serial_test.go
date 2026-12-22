package normal

import "testing"

// A1's ONE NORMAL FORM FOR A METER SERIAL (`chk_dev_serial_normal`, `chk_mf_serial_normal`): NFC, surrounding whitespace
// removed, ASCII letters upper-cased and nothing else upper-cased. The registration stores it and a gateway compares
// in it (A4 §5.5), so each vector names one limb of the rule, and the last ones that it leaves alone.
func TestASerialIsPutInA1sOneNormalForm(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"already normal", "SN-INV-2025-0041", "SN-INV-2025-0041"},
		{"lower-case ASCII", "sn-inv-2025-0041", "SN-INV-2025-0041"},
		{"mixed case", "Sn-Inv-2025-0041", "SN-INV-2025-0041"},
		{"surrounding spaces", "  SN-123 ", "SN-123"},
		{"surrounding tab and newline", "\tSN-123\n", "SN-123"},
		{"surrounding no-break space", "\u00a0SN-123\u00a0", "SN-123"},
		{"inner space kept", "SN 123", "SN 123"},
		{"decomposed to composed", "sn-e\u0301", "SN-\u00e9"},
		{"precomposed non-ASCII left as typed", "sn-\u00e9", "SN-\u00e9"},
		{"Arabic left as typed", "\u0639\u062f\u0627\u062f-7", "\u0639\u062f\u0627\u062f-7"},
		{"ASCII-only upper-casing: dotless i stays", "sn-\u0131", "SN-\u0131"},
		{"empty", "", ""},
		{"blank", "   ", ""},
	} {
		if got := Serial(c.in); got != c.want {
			t.Errorf("%s: Serial(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
		if got := Serial(c.want); got != c.want {
			t.Errorf("%s: the normal form %q is not a fixed point: %q", c.name, c.want, got)
		}
	}
}

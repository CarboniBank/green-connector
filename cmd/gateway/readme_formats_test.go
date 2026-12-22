package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/CarboniBank/green-verifier/head"
)

// TestTheREADMEStatesTheFormatsThisVersionSpeaks holds README.md's "Formats this version speaks" table to the source:
// the head's sv is the verifier's head.SV, and each CSV header is the constant the row names, byte for byte. A format
// that moves cannot leave the README stating the old one.
func TestTheREADMEStatesTheFormatsThisVersionSpeaks(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	start := strings.Index(text, "## Formats this version speaks\n")
	if start < 0 {
		t.Fatal(`README.md has no "## Formats this version speaks" section`)
	}
	section := text[start+1:]
	if end := strings.Index(section, "\n## "); end >= 0 {
		section = section[:end]
	}
	want := map[string]string{
		"`head.SV` of the open verifier": "`sv` " + strconv.Itoa(head.SV),
		"`fileHeader`":                   "`" + fileHeader + "`",
		"`fileSerialHeader`":             "`" + fileSerialHeader + "`",
		"`deviceMapFileHeader`":          "`" + deviceMapFileHeader + "`",
	}
	row := regexp.MustCompile(`(?m)^\| [^|]+ \| ([^|]+) \| ([^|]+) \|$`)
	got := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(section, -1) {
		got[strings.TrimSpace(m[2])] = strings.TrimSpace(m[1])
	}
	delete(got, "Held by")
	for k, v := range want {
		if got[k] != v {
			t.Errorf("README.md's row held by %s states %q; the source gives %q", k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("README.md's formats table has a row held by %s, which this test does not hold", k)
		}
	}
}

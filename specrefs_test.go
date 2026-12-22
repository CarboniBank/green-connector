package connector_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// EVERY IDENTIFIER THE SOURCE CITES IS LISTED IN SPEC-REFERENCES.md. This module cites the Carboni Green specification
// by identifier — a section (`A2 §3.1`), a business rule (`BR-DEV-06`), an architecture decision
// (`ADR-009`), a decision-log entry (`E303`) — and the specification is not published here, so SPEC-REFERENCES.md
// says what each one names. That file is generated in the registry's repository, where a check also holds every
// identifier to the specification itself and the file to the regeneration. This test is the module's own half: a
// citation added here with no line there fails, and says where the line comes from.
func TestEveryCitedIdentifierIsListed(t *testing.T) {
	raw, err := os.ReadFile("SPEC-REFERENCES.md")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([^`|]+)` \\|").FindAllStringSubmatch(string(raw), -1) {
		listed[m[1]] = true
	}
	if len(listed) < 20 {
		t.Fatalf("SPEC-REFERENCES.md lists %d identifiers; the reader did not see the file", len(listed))
	}
	cited := map[string]string{}
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") && path != "." {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, id := range identifiers(string(src)) {
			if _, seen := cited[id]; !seen {
				cited[id] = path
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The known positive: a scan that finds no citation has not read the source.
	if len(cited) < 20 {
		t.Fatalf("the scan found %d identifiers in the source; it did not see the module", len(cited))
	}
	for id, path := range cited {
		if !listed[id] {
			t.Errorf("%s cites %s, which SPEC-REFERENCES.md does not list: the file is generated in the registry's "+
				"repository from this module's source, and is due a regeneration there", path, id)
		}
	}
}

var (
	sectionCite = regexp.MustCompile(`\b(A[1-6]|00) §§? ?([0-9]+[a-z]?(?:\.[0-9]+[a-z]?)*)`)
	ruleCite    = regexp.MustCompile(`\b(?:BR-[A-Z]+-[0-9]+[a-z]?|US-[0-9]+[a-z]?|ADR-[0-9]{3})\b`)
	entryCite   = regexp.MustCompile("E[1-9][0-9]{0,2}")
)

// identifiers is the identifiers a text cites in the forms written with their own prefix. A bare section sign after an
// earlier document name is the registry's check to attribute; a decision-log entry is an E-number standing alone, never part of
// a longer word, a hex string or an encoded value.
func identifiers(text string) []string {
	var out []string
	for _, m := range sectionCite.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1]+" §"+strings.TrimRight(m[2], "."))
	}
	out = append(out, ruleCite.FindAllString(text, -1)...)
	for _, loc := range entryCite.FindAllStringIndex(text, -1) {
		if loc[0] > 0 && strings.ContainsRune(wordish, rune(text[loc[0]-1])) {
			continue
		}
		if loc[1] < len(text) && strings.ContainsRune(wordish, rune(text[loc[1]])) {
			continue
		}
		out = append(out, text[loc[0]:loc[1]])
	}
	return out
}

const wordish = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_+/=-"

// The scan is held to its own forms: what it must find, and what it must not read as a citation.
func TestTheIdentifierScanReadsTheFormsItClaims(t *testing.T) {
	got := strings.Join(identifiers("(A2 §3.1, §3.4; A4 §5.3; BR-DEV-06, ADR-009; decision-log E303) U+E000 0xE9 /E7+ E9x"), " ")
	if want := "A2 §3.1 A4 §5.3 BR-DEV-06 ADR-009 E303"; got != want {
		t.Fatalf("the scan read %q, want %q", got, want)
	}
}

package connector_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const (
	self     = "github.com/CarboniBank/green-connector"
	verifier = "github.com/CarboniBank/green-verifier"
)

// THE MODULE IMPORTS NOTHING OF THE REGISTRY'S (A6 §2.3, decision-log E368). The dependency runs one way: the registry
// imports this module, and this module imports the open verifier and nothing else of Carboni's. An operator can
// therefore build the gateway from this repository alone, and what it signs is decided by code anyone can read.
// go.mod requires no module of the registry's, and no package's transitive dependency set — its tests' included —
// names one.
func TestTheConnectorImportsNothingOfTheRegistry(t *testing.T) {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(mod), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		// The one replace this module may carry points the verifier at the tree it is built beside, before the
		// verifier's first tag; the export that makes this module's own repository removes it.
		if f[0] == "replace" && (len(f) < 2 || f[1] != verifier) {
			t.Errorf("go.mod replaces a module other than the verifier: %q", line)
		}
		for _, w := range f {
			if w == "github.com/CarboniBank/green" || strings.HasPrefix(w, "github.com/CarboniBank/green/") {
				t.Errorf("go.mod names the registry's module: %q", line)
			}
		}
	}
	out, err := exec.Command("go", "list", "-deps", "-test", "-f", "{{.ImportPath}}", "./...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err) // not a skip: a gate that cannot list has verified nothing
	}
	own, verifiers := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		d, _, _ := strings.Cut(line, " ")
		switch {
		case registryPath(d):
			t.Errorf("the connector depends on %s", d)
		case strings.HasPrefix(d, self):
			own++
		case strings.HasPrefix(d, verifier):
			verifiers++
		case strings.HasPrefix(d, "github.com/CarboniBank/"):
			t.Errorf("the connector depends on %s, which is neither its own nor the verifier's", d)
		}
	}
	// The known positives: the listing must see the module's own packages and the verifier's, or every verdict above
	// is vacuous.
	if own < 5 || verifiers < 1 {
		t.Fatalf("go list saw %d of the module's own packages and %d of the verifier's; the check cannot see the dependency set", own, verifiers)
	}
}

// registryPath reports an import path of the registry's module: the module itself or a package under it. The
// verifier's and this module's paths share its prefix as text and are not under it.
func registryPath(p string) bool {
	return p == "github.com/CarboniBank/green" || strings.HasPrefix(p, "github.com/CarboniBank/green/")
}

// The check is held to known positives and negatives: a path under the registry's internal/ is what it refuses, and
// the two published modules' paths are not mistaken for it.
func TestTheImportCheckRefusesARegistryPath(t *testing.T) {
	for p, want := range map[string]bool{
		"github.com/CarboniBank/green/internal/measure": true, "github.com/CarboniBank/green": true,
		"github.com/CarboniBank/green-connector/batch": false, "github.com/CarboniBank/green-verifier/head": false,
	} {
		if registryPath(p) != want {
			t.Errorf("registryPath(%q) = %v, want %v", p, !want, want)
		}
	}
}

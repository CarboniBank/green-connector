package standin

import (
	"strings"
	"testing"
)

// THE GATEWAY DECLARATION READS TWO VALUES AND NOTHING ELSE (decision-log E288): unset declares nothing, each
// variable admits exactly its stand-in, and a misspelt value is an error rather than a silent "none".
func TestTheGatewayDeclarationReadsExactlyItsTwoStandIns(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	d, err := ReadGatewayDeclaration(env(nil))
	if err != nil || d.Simulator || d.DevKey || len(d.StandIns()) != 0 || len(d.MainnetRefusals()) != 0 {
		t.Fatalf("unset: %+v %v — want nothing declared", d, err)
	}
	d, err = ReadGatewayDeclaration(env(map[string]string{GatewaySourceVar: "simulator", GatewayKeyVar: " dev "}))
	if err != nil || !d.Simulator || !d.DevKey || len(d.StandIns()) != 2 || len(d.MainnetRefusals()) != 2 {
		t.Fatalf("both declared: %+v %v", d, err)
	}
	// The retired stand-in is refused by name (decision-log E288, removed by E303), never read as nothing declared.
	if _, err := ReadGatewayDeclaration(env(map[string]string{GatewayKeyVar: "carboni-held"})); err == nil ||
		!strings.Contains(err.Error(), "retired") {
		t.Errorf("carboni-held: %v — want the retired declaration refused by name", err)
	}
	for v, bad := range map[string]string{GatewaySourceVar: "Simulator", GatewayKeyVar: "operator"} {
		if _, err := ReadGatewayDeclaration(env(map[string]string{v: bad})); err == nil || !strings.Contains(err.Error(), v) {
			t.Errorf("%s=%s: %v — want an error naming the variable", v, bad, err)
		}
	}
}

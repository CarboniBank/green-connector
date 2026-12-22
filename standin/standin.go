package standin

import (
	"fmt"
	"strings"
)

// THE METERING GATEWAY'S TWO STAND-INS, AS A DEPLOYMENT DECLARES THEM (A4 §5.5, A6 §1.4, decision-log E288, E303).
//
// The gateway (cmd/gateway) is an operator's process, not the registry's, so on a real deployment the registry knows
// nothing of how the operator reads its meters or holds its key. A deployment that runs the gateway beside the registry
// for Carboni's own Measurement Body may run it on two stand-ins: the SIMULATOR source, and the development signer of a
// CARBONI-custody operator's key (`-key-custody dev`, the key a file rather than its Transit key). Each is a downgrade,
// and a downgrade is a line in a file someone wrote (decision-log E201): the deployment's stand-ins file names it, the
// server lists it on /ready, warns at startup and refuses it on mainnet, and the gateway refuses to run it unless its
// own environment carries the same declaration.
const (
	// GatewaySourceVar declares that the deployment's gateway reads the simulator source: `simulator`, or unset.
	GatewaySourceVar = "CARBONI_METER_GATEWAY_SOURCE"
	// GatewayKeyVar declares that the deployment's gateway signs a CARBONI-custody operator's batches with the
	// development stand-in key: `dev`, or unset.
	GatewayKeyVar = "CARBONI_METER_GATEWAY_OPERATOR_KEY"

	gatewaySimulator = "simulator"
	gatewayDevKey    = "dev"
	// gatewayCarboniHeld is the retired stand-in (decision-log E288, removed by E303): a Path-A operator's own key held
	// by Carboni. Refused by name, so a stand-ins file still carrying it fails the start rather than reading as none.
	gatewayCarboniHeld = "carboni-held"
)

// GatewayDeclaration is what a deployment's stand-ins file declares about the metering gateway it runs.
type GatewayDeclaration struct {
	// Simulator: the gateway's readings are the simulator's, not a meter's.
	Simulator bool
	// DevKey: the gateway signs a CARBONI-custody operator's batches with the development stand-in key, a file, not the
	// operator's own Transit key (A6 §1.4).
	DevKey bool
}

// ReadGatewayDeclaration reads the two declarations. Unset is no stand-in; any value but the one each admits is an
// error, so a misspelt declaration refuses the start rather than reading as none.
func ReadGatewayDeclaration(getenv func(string) string) (GatewayDeclaration, error) {
	var d GatewayDeclaration
	switch v := strings.TrimSpace(getenv(GatewaySourceVar)); v {
	case "":
	case gatewaySimulator:
		d.Simulator = true
	default:
		return GatewayDeclaration{}, fmt.Errorf("%s=%q: the one stand-in it declares is %q (A4 §5.5); a gateway reading a "+
			"real source declares nothing", GatewaySourceVar, v, gatewaySimulator)
	}
	switch v := strings.TrimSpace(getenv(GatewayKeyVar)); v {
	case "":
	case gatewayDevKey:
		d.DevKey = true
	case gatewayCarboniHeld:
		return GatewayDeclaration{}, fmt.Errorf("%s=%s is retired (decision-log E288, removed by E303): Carboni no longer "+
			"holds a Path-A operator's key; an operator in Carboni's custody is admitted CARBONI and its gateway signs with "+
			"its Transit key (-key-custody transit) — remove the declaration", GatewayKeyVar, v)
	default:
		return GatewayDeclaration{}, fmt.Errorf("%s=%q: the one stand-in it declares is %q (A6 §1.4); a gateway signing "+
			"with an operator's own key or its Transit key declares nothing", GatewayKeyVar, v, gatewayDevKey)
	}
	return d, nil
}

// StandIns names each declared stand-in as /ready lists it: the variable, its value, and what it means.
func (d GatewayDeclaration) StandIns() []string {
	var out []string
	if d.Simulator {
		out = append(out, GatewaySourceVar+"="+gatewaySimulator+" (the metering gateway reads simulated readings, "+
			"not a meter's: the demo instance's live simulator, A4 §5.5)")
	}
	if d.DevKey {
		out = append(out, GatewayKeyVar+"="+gatewayDevKey+" (the metering gateway signs a CARBONI-custody operator's "+
			"batches with a key read from a file, not the operator's own Transit key, A6 §1.4)")
	}
	return out
}

// MainnetRefusals is why a mainnet start is refused under the declaration: neither stand-in is admitted there.
func (d GatewayDeclaration) MainnetRefusals() []string {
	var out []string
	if d.Simulator {
		out = append(out, GatewaySourceVar+"="+gatewaySimulator+": simulated readings would anchor and issue as "+
			"metered energy (A4 §5.5, decision-log E288)")
	}
	if d.DevKey {
		out = append(out, GatewayKeyVar+"="+gatewayDevKey+": a CARBONI-custody operator's key in a file, not in its own "+
			"Transit key (A6 §1.4, decision-log E303)")
	}
	return out
}

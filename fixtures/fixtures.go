// Package fixtures holds the worked vectors and the golden door bodies as files, for this module's tests and for the
// tests of anything that implements the other side of the door.
//
//   - vectors/readings.json — A2 §3.1's worked readings vector: the batch, its canonical readings document byte for
//     byte, the document's length and its readings_hash.
//   - bodies/*.json — bodies exactly as the gateway posts them (A4 §5.1), built from fixed inputs under a fixed
//     operator key and fixed batch secrets; bodies/manifest.json names each with the public key it verifies under.
//     Hourly and fifteen-minute intervals, sent by an hourly gateway.
//   - bodies-ten-minute/*.json — the same for a head-end that exports ten-minute intervals, sent by a daily gateway:
//     a UTC day of 144 intervals under a head of 24 hourly leaves, and one hour of six. Its own manifest.json.
//
// The gateway's own tests rebuild every body from its inputs and require these bytes, so a change to what the gateway
// signs or sends fails here first. The registry's tests feed the same files to its door, so the door accepts what the
// gateway sends.
//
// The key and the secrets in these files are test values, published on purpose. They sign nothing anywhere.
package fixtures

import "embed"

// FS is the fixture tree: vectors/, bodies/ and bodies-ten-minute/.
//
//go:embed vectors bodies bodies-ten-minute
var FS embed.FS

// Manifest is bodies/manifest.json.
type Manifest struct {
	// Network is the network every head names.
	Network string `json:"network"`
	// OperatorID is the operator every body names, and OperatorPublicKey the Ed25519 key, 64 hex characters, every
	// signature verifies under.
	OperatorID        string `json:"operator_id"`
	OperatorPublicKey string `json:"operator_public_key"`
	Bodies            []Body `json:"bodies"`
}

// Body is one golden body: its file under bodies/, and the two values the gateway journals for it.
type Body struct {
	File         string `json:"file"`
	ReadingsHash string `json:"readings_hash"`
	HeadDigest   string `json:"head_digest"`
}

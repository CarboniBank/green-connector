package batch

import (
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/CarboniBank/green-verifier/head"
)

// ErrBatchSignatureInvalid maps to 403 BATCH_SIGNATURE_INVALID (A4 §5.3).
//
// Every failure mode of verification returns this one error: a wrong key, a wrong
// construction, a tampered head and a malformed input are indistinguishable to the caller
// deliberately, because the alternative tells whoever is probing which of those they got
// closest to.
var ErrBatchSignatureInvalid = errors.New("BATCH_SIGNATURE_INVALID")

// VerifyBatchSignature checks the operator's Ed25519 batch signature over the head it sent.
//
// The signature is over the head's signed document {sv, topic, payload} — the digest's 32 raw bytes — the one
// construction every topic uses (A2 §2, §3.1). A signature over the bare readings hash, the earlier construction,
// verifies over nothing here. The caller supplies the public key, because resolving WHICH key is a separate act with
// its own rule: the operator's registered key as at the message's consensus timestamp (`account_key_registrations`, A2
// §3.4's interval idiom), never simply "the operator's current key".
//
// WHAT THIS SIGNATURE IS WORTH, stated because the design is explicit about it and code that
// treats it as more would be lying: under CARBONI custody the operator's key is in Carboni's
// Vault Transit (A6 §1.4), so the signature is Carboni's internal control over its own
// Measurement Body, not a third-party root of trust (A6 §3). It becomes a genuine third-party
// attestation only under OPERATOR custody, where the operator alone holds the key (A2 §3.1).
func VerifyBatchSignature(h head.Head, pub ed25519.PublicKey, sig []byte) error {
	// Both arguments here are attacker-reachable — the key comes from a database row an operator registered, the
	// signature straight off the wire — so the sizes are checked rather than trusted.
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: public key is %d bytes, want %d",
			ErrBatchSignatureInvalid, len(pub), ed25519.PublicKeySize)
	}
	if len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("%w: signature is %d bytes, want %d",
			ErrBatchSignatureInvalid, len(sig), ed25519.SignatureSize)
	}
	if _, err := h.Digest(); err != nil {
		return fmt.Errorf("%w: %s", ErrBatchSignatureInvalid, err)
	}
	if !head.Verify(h, pub, sig) {
		return fmt.Errorf("%w: signature does not verify over the head's signed document", ErrBatchSignatureInvalid)
	}
	return nil
}

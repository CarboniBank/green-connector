package keyref

import (
	"crypto/ed25519"
	"encoding/hex"
	"testing"

	"github.com/CarboniBank/green-verifier/multibase"
)

// A TRANSIT LOCATOR IS READ EXACTLY (A1 `chk_accounts_signing_key_ref`): `vault-transit:<instance>/<mount>/<key>#v<n>`
// with a pinned version of at least 1, and nothing else — a locator with no version would sign under whatever is
// latest.
func TestATransitLocatorIsReadExactly(t *testing.T) {
	r, err := ParseTransitRef("vault-transit:vault-01/transit/operator-op-eg-0101#v3")
	if err != nil || r != (TransitRef{Instance: "vault-01", Mount: "transit", Key: "operator-op-eg-0101", Version: 3}) {
		t.Fatalf("parsed %+v, %v", r, err)
	}
	if r.String() != "vault-transit:vault-01/transit/operator-op-eg-0101#v3" {
		t.Errorf("rendered %s", r)
	}
	for _, bad := range []string{
		"", "vault-01/transit/key#v1", "vault-transit:vault-01/transit/key", "vault-transit:vault-01/transit/key#v0",
		"vault-transit:vault-01/transit/key#v-1", "vault-transit:vault-01/transit/key#vlatest", "vault-transit:vault-01/key#v1",
		"vault-transit:vault-01/transit/a/b#v1", "vault-transit:/transit/key#v1", "vault-transit:vault-01//key#v1",
		"vault-transit:vault-01/transit/#v1", "file:/etc/key",
	} {
		if r, err := ParseTransitRef(bad); err == nil {
			t.Errorf("%q was read as %+v", bad, r)
		}
	}
}

// A VAULT ADDRESS IN CLEAR IS ONE OFF THIS MACHINE'S LOOPBACK: https anywhere is not, http to loopback is not, and an
// address that does not parse is treated as clear rather than waved through.
func TestPlainHTTPIsClearOffLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		"https://vault.example:8200": false, "http://127.0.0.1:8200": false, "http://localhost:8200": false,
		"http://[::1]:8200": false, "http://10.0.0.5:8200": true, "http://vault.example:8200": true,
		"http://127.0.0.1.example:8200": true, "://nonsense": true,
	} {
		if got := PlainHTTP(addr); got != want {
			t.Errorf("PlainHTTP(%q) = %v, want %v", addr, got, want)
		}
	}
}

// A PUBLIC KEY IS READ IN ITS TWO FORMS AND NO OTHER: multibase z… over 32 raw bytes, or 64 hex characters.
func TestAPublicKeyIsReadInItsTwoForms(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{multibase.Encode(pub), hex.EncodeToString(pub)} {
		got, err := PublicKey("-public-key", v)
		if err != nil || !got.Equal(pub) {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, bad := range []string{"", "z", hex.EncodeToString(pub[:31]), multibase.Encode(pub[:31]), "ed25519:" + hex.EncodeToString(pub)} {
		if _, err := PublicKey("-public-key", bad); err == nil {
			t.Errorf("%q was read as a key", bad)
		}
	}
}

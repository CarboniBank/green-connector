// Package keyref reads how configuration names an operator's signing key: the locator of a key held in Vault Transit,
// the registered Ed25519 public key every signature is verified under, and whether a Vault address is reached in clear.
//
// A leaf: it reaches no network and no file.
package keyref

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/CarboniBank/green-verifier/multibase"
)

// TransitRef is a key locator in `accounts.signing_key_ref`'s Transit form, `vault-transit:<instance>/<mount>/<key>#v<n>`
// (A1 `chk_accounts_signing_key_ref`): the instance by its A6 §1.2 name, the mount, the key, and the pinned version.
type TransitRef struct {
	Instance, Mount, Key string
	Version              int
}

// String renders the locator in its stored form.
func (r TransitRef) String() string {
	return fmt.Sprintf("vault-transit:%s/%s/%s#v%d", r.Instance, r.Mount, r.Key, r.Version)
}

// ParseTransitRef reads a Transit locator; any other form is an error.
func ParseTransitRef(s string) (TransitRef, error) {
	rest, ok := strings.CutPrefix(s, "vault-transit:")
	if !ok {
		return TransitRef{}, fmt.Errorf("vault: %q is not a vault-transit locator", s)
	}
	path, ver, ok := strings.Cut(rest, "#v")
	parts := strings.Split(path, "/")
	v, err := strconv.Atoi(ver)
	if !ok || err != nil || v < 1 || len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return TransitRef{}, fmt.Errorf("vault: %q is not vault-transit:<instance>/<mount>/<key>#v<n>", s)
	}
	return TransitRef{Instance: parts[0], Mount: parts[1], Key: parts[2], Version: v}, nil
}

// PlainHTTP reports whether the instance is reached without TLS anywhere but this machine's loopback. A mainnet
// start refuses it: the AppRole's secret_id and every signature would cross a network in clear.
func PlainHTTP(addr string) bool {
	u, err := url.Parse(addr)
	if err != nil {
		return true
	}
	if u.Scheme == "https" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())
}

// PublicKey reads an Ed25519 public key as configuration names it: A1's multibase form (z…, 32 raw bytes) or 64 hex
// characters. name is the flag or variable the value came from, for the error.
func PublicKey(name, v string) (ed25519.PublicKey, error) {
	if v == "" {
		return nil, fmt.Errorf("%s is not set", name)
	}
	if b, err := hex.DecodeString(v); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	b, err := multibase.Decode(v)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%s is not an Ed25519 public key (multibase z… or 64 hex characters)", name)
	}
	return ed25519.PublicKey(b), nil
}

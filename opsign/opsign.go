// Package opsign is how an operator's own process — the metering gateway, and the simulator standing in for a meter —
// signs a batch digest under the custody the operator's admission declared (A6 §1.4, A4 §5.5; decision-log E303):
//
//   - `operator`: the operator's own Ed25519 seed, a file on the operator's host (an OPERATOR-custody key);
//   - `transit`: a CARBONI-custody operator's own key in Vault Transit, under the process's own AppRole, sign-only — the
//     process holds no private key material and reads none;
//   - `dev`: a CARBONI-custody key from CARBONI_OPERATOR_SIGNER_KEY on a deployment without Vault, the development
//     stand-in for `transit`: declared, listed on /ready by the registry, logged, refused on mainnet.
//
// Every signature is verified under the operator's registered public key before it is used: a sign-only identity cannot
// read its key, so a wrong key or version is caught here and nothing is sent.
//
// It reaches the operator's seed file or its Transit key, and nothing else.
package opsign

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/CarboniBank/green-connector/internal/transit"
	"github.com/CarboniBank/green-connector/keyref"
	"github.com/CarboniBank/green-verifier/multibase"
)

// The custody modes, as `-key-custody` names them.
const (
	Operator = "operator"
	Transit  = "transit"
	Dev      = "dev"
)

// DevKeyVar is the development stand-in's key: the hex seed of a CARBONI-custody operator's key.
const DevKeyVar = "CARBONI_OPERATOR_SIGNER_KEY"

// Signer signs a batch's 32-byte canonical-payload digest under the operator's key.
type Signer interface {
	Sign(ctx context.Context, digest []byte) ([]byte, error)
	// Mode is the custody mode, for the log.
	Mode() string
}

// Config is what a process's flags and environment give the signer.
type Config struct {
	Mode string
	// KeyFile is the operator's seed (mode operator).
	KeyFile string
	// PublicKey is the operator's registered key, multibase z… or 64 hex (modes transit and dev; for operator it is
	// optional and, when given, must be the seed's).
	PublicKey string
	// SigningKeyRef, VaultAddr, RoleIDFile, SecretIDFile, CAFile reach the Transit key (mode transit).
	SigningKeyRef, VaultAddr, RoleIDFile, SecretIDFile, CAFile string
	// Network is the registry's network, where the process knows it: on mainnet a Transit instance reached over plain
	// HTTP anywhere but loopback is refused, as the registry's own processes refuse it (keyref.PlainHTTP).
	Network string
	Getenv  func(string) string
}

// ErrUnverified is a signature that does not verify under the registered public key: the run sends nothing.
var ErrUnverified = errors.New("opsign: the signature does not verify under the operator's registered public key")

// Open builds the signer the configuration names, refusing any combination the mode does not admit.
func Open(c Config) (Signer, error) {
	switch c.Mode {
	case Operator:
		if c.SigningKeyRef != "" || c.VaultAddr != "" {
			return nil, errors.New("-key-custody operator signs with the operator's own seed (-key-file) and reaches no Vault")
		}
		priv, err := seedFile(c.KeyFile)
		if err != nil {
			return nil, err
		}
		pub, ok := priv.Public().(ed25519.PublicKey)
		if !ok {
			return nil, errors.New("-key-file: the seed does not yield an Ed25519 public key")
		}
		if c.PublicKey != "" {
			want, err := keyref.PublicKey("-public-key", c.PublicKey)
			if err != nil {
				return nil, err
			}
			if !want.Equal(pub) {
				return nil, fmt.Errorf("-key-file holds the key %s, not the registered -public-key", multibase.Encode(pub))
			}
		}
		return verified{local{priv, Operator}, pub}, nil
	case Transit:
		if c.KeyFile != "" {
			return nil, errors.New("-key-custody transit reads no seed: the key is the operator's own Transit key (-key-file refused)")
		}
		pub, err := keyref.PublicKey("-public-key", c.PublicKey)
		if err != nil {
			return nil, fmt.Errorf("%w: every signature is verified under the registered key before it is sent", err)
		}
		ref, err := keyref.ParseTransitRef(c.SigningKeyRef)
		if err != nil {
			return nil, fmt.Errorf("-signing-key-ref: %w", err)
		}
		if strings.EqualFold(c.Network, "mainnet") && keyref.PlainHTTP(c.VaultAddr) {
			return nil, fmt.Errorf("-vault-addr %s is plain HTTP off loopback: refused on mainnet, where the AppRole's "+
				"secret_id and every signature would cross a network in clear", c.VaultAddr)
		}
		roleID, err := readTrimmed("-vault-role-id-file", c.RoleIDFile)
		if err != nil {
			return nil, err
		}
		secretID, err := readTrimmed("-vault-secret-id-file", c.SecretIDFile)
		if err != nil {
			return nil, err
		}
		cl, err := transit.New(transit.Config{Name: ref.Instance, Addr: c.VaultAddr, RoleID: roleID, SecretID: secretID,
			CAFile: c.CAFile, Mount: ref.Mount})
		if err != nil {
			return nil, err
		}
		return verified{transitKey{cl, ref}, pub}, nil
	case Dev:
		if c.KeyFile != "" || c.SigningKeyRef != "" {
			return nil, errors.New("-key-custody dev signs with " + DevKeyVar + " and names no -key-file or -signing-key-ref")
		}
		pub, err := keyref.PublicKey("-public-key", c.PublicKey)
		if err != nil {
			return nil, err
		}
		seed, err := hex.DecodeString(strings.TrimSpace(c.Getenv(DevKeyVar)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, fmt.Errorf("%s must hold %d hex-encoded bytes", DevKeyVar, ed25519.SeedSize)
		}
		return verified{local{ed25519.NewKeyFromSeed(seed), Dev}, pub}, nil
	}
	return nil, fmt.Errorf("-key-custody %q: want operator, transit or dev (A6 §1.4)", c.Mode)
}

type local struct {
	priv ed25519.PrivateKey
	mode string
}

func (l local) Sign(_ context.Context, d []byte) ([]byte, error) { return ed25519.Sign(l.priv, d), nil }
func (l local) Mode() string                                     { return l.mode }

type transitKey struct {
	c   *transit.Client
	ref keyref.TransitRef
}

func (t transitKey) Sign(ctx context.Context, d []byte) ([]byte, error) {
	return t.c.SignRef(ctx, t.ref, d)
}
func (t transitKey) Mode() string { return Transit }

// verified holds every signature to the registered key before it is returned.
type verified struct {
	s   Signer
	pub ed25519.PublicKey
}

func (v verified) Sign(ctx context.Context, d []byte) ([]byte, error) {
	sig, err := v.s.Sign(ctx, d)
	if err != nil {
		return nil, err
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(v.pub, d, sig) {
		return nil, ErrUnverified
	}
	return sig, nil
}
func (v verified) Mode() string { return v.s.Mode() }

// seedFile reads the operator's Ed25519 seed from its file: hex, surrounding whitespace ignored.
func seedFile(path string) (ed25519.PrivateKey, error) {
	if path == "" {
		return nil, errors.New("-key-file is required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-key-file: %w", err)
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("-key-file %s must hold %d hex-encoded bytes", path, ed25519.SeedSize)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func readTrimmed(flag, path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("%s is required for -key-custody transit", flag)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", flag, err)
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", fmt.Errorf("%s %s is empty", flag, path)
	}
	return v, nil
}

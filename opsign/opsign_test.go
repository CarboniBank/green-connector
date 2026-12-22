package opsign

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CarboniBank/green-verifier/multibase"
)

// fakeTransit is a Vault instance as the gateway's AppRole meets it: a login and one sign route, signing with `priv`
// at version 1. It counts signing calls.
func fakeTransit(t *testing.T, priv ed25519.PrivateKey, key string) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/approle/login":
			if err := json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "t", "lease_duration": 3600}}); err != nil {
				t.Error(err)
			}
		case "/v1/transit/sign/" + key:
			atomic.AddInt32(&calls, 1)
			var in struct {
				Input string `json:"input"`
			}
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			msg, err := base64.StdEncoding.DecodeString(in.Input)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
			if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"signature": "vault:v1:" + sig, "key_version": 1}}); err != nil {
				t.Error(err)
			}
		default:
			w.WriteHeader(403)
			if _, err := w.Write([]byte(`{"errors":["permission denied"]}`)); err != nil {
				t.Error(err)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func genKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func files(t *testing.T) (string, string) {
	t.Helper()
	d := t.TempDir()
	role, secret := filepath.Join(d, "role-id"), filepath.Join(d, "secret-id")
	for p, v := range map[string]string{role: "role", secret: "secret"} {
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return role, secret
}

// THE TRANSIT MODE HOLDS NO KEY (A6 §1.4, roadmap's demand on the Path B signer): it reads no seed — a -key-file is
// refused — and signs through the provider; a signature from a key that is not the registered one is refused before it
// is used, so a gateway on the wrong key or version sends nothing.
func TestTheTransitModeReadsNoSeedAndVerifiesBeforeUse(t *testing.T) {
	pub, priv := genKey(t)
	srv, calls := fakeTransit(t, priv, "operator-op-eg-0001")
	role, secret := files(t)
	base := Config{Mode: Transit, PublicKey: multibase.Encode(pub), SigningKeyRef: "vault-transit:vault-01/transit/operator-op-eg-0001#v1",
		VaultAddr: srv.URL, RoleIDFile: role, SecretIDFile: secret, Getenv: func(string) string { return "" }}

	withSeed := base
	withSeed.KeyFile = filepath.Join(t.TempDir(), "seed")
	if _, err := Open(withSeed); err == nil || !strings.Contains(err.Error(), "reads no seed") {
		t.Fatalf("a -key-file under transit: %v — want it refused", err)
	}
	s, err := Open(base)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := s.(verified)
	if !ok {
		t.Fatalf("the signer is %T, not the verifying wrapper", s)
	}
	if _, ok := v.s.(transitKey); !ok {
		t.Fatalf("the transit signer is %T, not the provider-backed one", v.s)
	}
	d := make([]byte, 32)
	sig, err := s.Sign(context.Background(), d)
	if err != nil || !ed25519.Verify(pub, d, sig) || atomic.LoadInt32(calls) != 1 {
		t.Fatalf("signed %v (calls %d)", err, atomic.LoadInt32(calls))
	}

	other, _ := genKey(t)
	wrong := base
	wrong.PublicKey = multibase.Encode(other)
	ws, err := Open(wrong)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Sign(context.Background(), d); !errors.Is(err, ErrUnverified) {
		t.Fatalf("a Transit signature under an unregistered key: %v — want ErrUnverified", err)
	}

	for addr, refused := range map[string]bool{"http://10.0.0.5:8200": true, "http://127.0.0.1:8201": false, "https://vault.example:8200": false} {
		m := base
		m.Network, m.VaultAddr = "mainnet", addr
		if _, err := Open(m); (err != nil) != refused {
			t.Errorf("mainnet over %s: %v — want refused=%v", addr, err, refused)
		}
	}

	elsewhere := base
	elsewhere.SigningKeyRef = "vault-transit:vault-01/transit/operator-op-eg-0002#v1"
	es, err := Open(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.Sign(context.Background(), d); err == nil {
		t.Fatal("a key the gateway's policy denies signed")
	}
}

// The development stand-in and the operator's own seed: each verified under the registered key, each refusing the
// configuration that is not its own.
func TestTheDevAndOperatorModesVerifyAndRefuseForeignConfiguration(t *testing.T) {
	pub, priv := genKey(t)
	env := map[string]string{DevKeyVar: hex.EncodeToString(priv.Seed())}
	getenv := func(k string) string { return env[k] }
	s, err := Open(Config{Mode: Dev, PublicKey: multibase.Encode(pub), Getenv: getenv})
	if err != nil {
		t.Fatal(err)
	}
	d := make([]byte, 32)
	if sig, err := s.Sign(context.Background(), d); err != nil || !ed25519.Verify(pub, d, sig) {
		t.Fatalf("dev: %v", err)
	}
	other, _ := genKey(t)
	bad, err := Open(Config{Mode: Dev, PublicKey: multibase.Encode(other), Getenv: getenv})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Sign(context.Background(), d); !errors.Is(err, ErrUnverified) {
		t.Fatalf("dev under an unregistered key: %v", err)
	}
	seed := filepath.Join(t.TempDir(), "seed")
	if err := os.WriteFile(seed, []byte(hex.EncodeToString(priv.Seed())), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]Config{
		"dev with a seed file":               {Mode: Dev, KeyFile: seed, PublicKey: multibase.Encode(pub), Getenv: getenv},
		"operator with a Transit locator":    {Mode: Operator, KeyFile: seed, SigningKeyRef: "vault-transit:vault-01/transit/k#v1"},
		"operator whose seed is not the key": {Mode: Operator, KeyFile: seed, PublicKey: multibase.Encode(other)},
		"the retired envelope mode":          {Mode: "envelope"},
		"the retired carboni-held mode":      {Mode: "carboni-held"},
	} {
		if _, err := Open(c); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
}

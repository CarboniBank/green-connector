package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// `gateway csr` MAKES THE OPERATOR'S mTLS KEY ON ITS OWN HOST AND THE REQUEST THE OPERATOR CA SIGNS (decision-log E353):
// the key mode 0600 and never overwritten, the request a PKCS#10 whose CN is the entity code and whose signature verifies
// under the key — and a certificate issued for that request loads beside the key as the gateway's client pair.
func TestCSRWritesAKeyAndARequestTheCASigns(t *testing.T) {
	dir := t.TempDir()
	keyOut, csrOut := filepath.Join(dir, "client.key"), filepath.Join(dir, "client.csr")
	var stdout, stderr strings.Builder
	code, err := run([]string{"csr", "-operator", "OP-EG-0007", "-key-out", keyOut, "-csr-out", csrOut},
		deps{log: &stderr, stdout: &stdout})
	if code != exitOK || err != nil {
		t.Fatalf("csr answered %d %v\n%s", code, err, stderr.String())
	}
	st, err := os.Stat(keyOut)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the key file: %v %v, want mode 0600", st, err)
	}
	rawKey, err := os.ReadFile(keyOut)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := pem.Decode(rawKey)
	if kb == nil || kb.Type != "PRIVATE KEY" {
		t.Fatalf("the key file holds no PKCS#8 block: %q", rawKey)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatalf("the key is %T, want ECDSA P-256", parsed)
	}
	if strings.Contains(stdout.String()+stderr.String(), strings.TrimSpace(string(rawKey))) ||
		strings.Contains(stdout.String()+stderr.String(), "PRIVATE KEY") {
		t.Fatal("csr printed the private key")
	}

	rawCSR, err := os.ReadFile(csrOut)
	if err != nil {
		t.Fatal(err)
	}
	cb, _ := pem.Decode(rawCSR)
	if cb == nil || cb.Type != "CERTIFICATE REQUEST" {
		t.Fatalf("the request file holds no CERTIFICATE REQUEST block: %q", rawCSR)
	}
	req, err := x509.ParseCertificateRequest(cb.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.CheckSignature(); err != nil {
		t.Fatalf("the request's signature does not verify: %v", err)
	}
	if req.Subject.CommonName != "OP-EG-0007" {
		t.Fatalf("the request names CN %q, want OP-EG-0007", req.Subject.CommonName)
	}
	if pub, ok := req.PublicKey.(*ecdsa.PublicKey); !ok || !pub.Equal(key.Public()) {
		t.Fatal("the request does not carry the written key's public half")
	}

	// A CA signing the request yields a certificate the gateway's TLS loader pairs with the key file.
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "OP-EG-0007"},
		NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, req.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if _, err := tls.X509KeyPair(certPEM, rawKey); err != nil {
		t.Fatalf("the issued certificate does not pair with the key file: %v", err)
	}

	// Neither file is ever overwritten, and a refused run leaves the first run's files as they were.
	for _, args := range [][]string{
		{"csr", "-operator", "OP-EG-0007", "-key-out", keyOut, "-csr-out", filepath.Join(dir, "other.csr")},
		{"csr", "-operator", "OP-EG-0007", "-key-out", filepath.Join(dir, "other.key"), "-csr-out", csrOut},
	} {
		if code, err := run(args, deps{log: &stderr, stdout: &stdout}); code != exitFault || err == nil {
			t.Fatalf("csr over an existing file (%v) answered %d %v, want a refusal", args, code, err)
		}
	}
	for _, p := range []string{filepath.Join(dir, "other.csr"), filepath.Join(dir, "other.key")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("a refused run left %s behind: %v", p, err)
		}
	}
	for p, want := range map[string][]byte{keyOut: rawKey, csrOut: rawCSR} {
		again, err := os.ReadFile(p)
		if err != nil || string(again) != string(want) {
			t.Fatalf("a refused run changed %s: %v", p, err)
		}
	}
}

// A request that could never name an admitted operator, or a command line missing a file, is refused before a key is made.
func TestCSRRefusesABadOperatorOrAMissingFile(t *testing.T) {
	dir := t.TempDir()
	k, c := filepath.Join(dir, "k"), filepath.Join(dir, "c")
	for _, args := range [][]string{
		{"csr", "-key-out", k, "-csr-out", c},
		{"csr", "-operator", "OP-EG-0007", "-csr-out", c},
		{"csr", "-operator", "OP-EG-0007", "-key-out", k},
		{"csr", "-operator", "op-eg-0007", "-key-out", k, "-csr-out", c},
		{"csr", "-operator", "OP-EG-0007/CN=EG-ERA", "-key-out", k, "-csr-out", c},
		{"csr", "-operator", "OP-EG-0007", "-key-out", k, "-csr-out", k},
		{"csr", "-operator", "OP-EG-0007", "-key-out", k, "-csr-out", c, "extra"},
	} {
		var stdout, stderr strings.Builder
		if code, err := run(args, deps{log: &stderr, stdout: &stdout}); code != exitFault || err == nil {
			t.Fatalf("%v answered %d %v, want a refusal", args, code, err)
		}
		for _, p := range []string{k, c} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("%v left %s behind", args, p)
			}
		}
	}
}

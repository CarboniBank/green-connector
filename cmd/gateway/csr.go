package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
)

// entityCodeShape is A1's `chk_entity_code_format` counter form: the CN the request names is the one the door compares
// with the payload's `operator_id` (A4 §5.3), so a code outside it could never be an admitted operator's.
var entityCodeShape = regexp.MustCompile(`^((OP|IN|BK)-)?[A-Z]{2}-[0-9]{4}$`)

// csr is `gateway csr -operator CODE -key-out FILE -csr-out FILE`: the operator's mTLS client key, made on its own host,
// and the PKCS#10 request it hands over at onboarding (A6 §1, *Operator CA key*; A4 §1.2; decision-log E353). The key
// is ECDSA P-256, the curve the operator CA and the door's own certificate use, written PKCS#8 to -key-out — created,
// never overwritten, mode 0600 — which is what the gateway's -cert-key reads. The request names the operator's
// entity_code as its subject CN and is signed by the key, which proves possession; the CA sets the issued certificate's
// CN itself. The private key is never printed: it leaves the file only when the gateway opens its TLS connection.
func csr(args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("gateway csr", flag.ContinueOnError)
	fs.SetOutput(stderr)
	operator := fs.String("operator", "", "the operator's entity_code: the subject CN the request names")
	keyOut := fs.String("key-out", "", "the file the private key is written to: created with mode 0600, never overwritten")
	csrOut := fs.String("csr-out", "", "the file the PEM certificate signing request is written to, never overwritten")
	if err := fs.Parse(args); err != nil {
		return exitFault, err
	}
	if *operator == "" || *keyOut == "" || *csrOut == "" || fs.NArg() != 0 {
		return exitFault, errors.New("usage: gateway csr -operator CODE -key-out FILE -csr-out FILE")
	}
	if !entityCodeShape.MatchString(*operator) {
		return exitFault, fmt.Errorf("csr: -operator %q is not an entity code", *operator)
	}
	if *keyOut == *csrOut {
		return exitFault, errors.New("csr: -key-out and -csr-out name the same file")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return exitFault, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: *operator}, SignatureAlgorithm: x509.ECDSAWithSHA256,
	}, key)
	if err != nil {
		return exitFault, fmt.Errorf("csr: building the request: %w", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return exitFault, err
	}
	// The request is created first, exclusively, so a refusal over an existing file leaves no key behind it.
	if err := writeNew(*csrOut, 0o644, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})); err != nil {
		return exitFault, fmt.Errorf("csr: %w (an existing file is never overwritten)", err)
	}
	if err := writeNew(*keyOut, 0o600, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})); err != nil {
		return exitFault, errors.Join(fmt.Errorf("csr: %w (an existing key is never overwritten)", err), os.Remove(*csrOut))
	}
	if _, err := fmt.Fprintf(stdout, "csr %s CN=%s\n", *csrOut, *operator); err != nil {
		return exitFault, err
	}
	if _, err := fmt.Fprintf(stderr, "the private key is in %s (mode 0600) and stays on this host; hand %s to Carboni at "+
		"onboarding, and pass the key to the gateway as -cert-key beside the certificate the operator CA returns\n",
		*keyOut, *csrOut); err != nil {
		return exitFault, err
	}
	return exitOK, nil
}

// writeNew creates path with mode perm — refusing one that exists — and writes body, removing the file on a failed write.
func writeNew(path string, perm os.FileMode, body []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(body)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return errors.Join(fmt.Errorf("writing %s: %w", path, err), os.Remove(path))
	}
	return nil
}

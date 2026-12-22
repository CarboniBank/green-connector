package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/CarboniBank/green-verifier/multibase"
)

// keygen is `gateway keygen -out FILE`: an OPERATOR-custody operator's signing key, made on its own host (A6 §1.4).
// It writes the Ed25519 seed, hex, to FILE — created, never overwritten, mode 0600 — which is what `-key-file` reads,
// and prints the public key as A1 pins it (multibase base58btc of the 32 raw bytes) for the operator's admission. The
// seed is never printed: it leaves the file only when the gateway reads it to sign.
func keygen(args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("gateway keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("out", "", "the file the seed is written to: created with mode 0600, never overwritten")
	if err := fs.Parse(args); err != nil {
		return exitFault, err
	}
	if *out == "" || fs.NArg() != 0 {
		return exitFault, errors.New("usage: gateway keygen -out FILE")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return exitFault, err
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return exitFault, fmt.Errorf("keygen: %w (an existing key is never overwritten)", err)
	}
	_, werr := f.WriteString(hex.EncodeToString(priv.Seed()) + "\n")
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return exitFault, errors.Join(fmt.Errorf("keygen: writing %s: %w", *out, err), os.Remove(*out))
	}
	if _, err := fmt.Fprintf(stdout, "public_key %s\n", multibase.Encode(pub)); err != nil {
		return exitFault, err
	}
	if _, err := fmt.Fprintf(stderr, "the seed is in %s (mode 0600); give the public_key above for the operator's "+
		"admission, and pass the file to the gateway as -key-file under -key-custody operator\n", *out); err != nil {
		return exitFault, err
	}
	return exitOK, nil
}

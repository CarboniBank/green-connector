package batch

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/CarboniBank/green-verifier/canonical"
	"github.com/CarboniBank/green-verifier/head"
)

func vectorHead(t *testing.T) head.Head {
	t.Helper()
	h, err := BuildHead(goldenBatch(t), head.KindRead, "testnet")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A2 §2 pins the construction: the message passed to Ed25519 is the 32 raw bytes of SHA-256 over the signed document
// {sv, topic, payload}, the payload the head — on Topic A as on every other topic. A4 §5.3: failure is 403
// BATCH_SIGNATURE_INVALID.
func TestVerifyBatchSignature_AcceptsASignatureOverTheHeadsSignedDocument(t *testing.T) {
	pub, priv := keyPair(t)
	h := vectorHead(t)
	d, err := h.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != sha256.Size {
		t.Fatalf("digest is %d bytes, want %d", len(d), sha256.Size)
	}
	if err := VerifyBatchSignature(h, pub, ed25519.Sign(priv, d)); err != nil {
		t.Fatalf("a signature over the head's signed document: %v", err)
	}
}

// The earlier construction — Ed25519 over the bare readings hash — verifies over nothing, and neither does a signature
// over the head's payload alone or over the hex rendering of the digest.
func TestVerifyBatchSignature_RejectsEveryOtherConstruction(t *testing.T) {
	pub, priv := keyPair(t)
	h := vectorHead(t)
	doc, err := ReadingsDocument(goldenBatch(t))
	if err != nil {
		t.Fatal(err)
	}
	bare := sha256.Sum256(doc)
	p, err := h.Payload()
	if err != nil {
		t.Fatal(err)
	}
	payloadOnly, err := sha256Of(p)
	if err != nil {
		t.Fatal(err)
	}
	d := digestOf(t, h)
	for name, msg := range map[string][]byte{
		"the bare readings hash":     bare[:],
		"the payload alone":          payloadOnly,
		"the digest's hex rendering": []byte(hexString(d)),
	} {
		if err := VerifyBatchSignature(h, pub, ed25519.Sign(priv, msg)); !errors.Is(err, ErrBatchSignatureInvalid) {
			t.Errorf("%s: err = %v, want ErrBatchSignatureInvalid", name, err)
		}
	}
}

func TestVerifyBatchSignature_RejectsATamperedHead(t *testing.T) {
	pub, priv := keyPair(t)
	h := vectorHead(t)
	d := digestOf(t, h)
	sig := ed25519.Sign(priv, d)
	h.TotalWh++
	if err := VerifyBatchSignature(h, pub, sig); !errors.Is(err, ErrBatchSignatureInvalid) {
		t.Fatalf("err = %v, want ErrBatchSignatureInvalid", err)
	}
}

func TestVerifyBatchSignature_RejectsAMalformedKeyOrSignature(t *testing.T) {
	pub, priv := keyPair(t)
	h := vectorHead(t)
	d := digestOf(t, h)
	sig := ed25519.Sign(priv, d)
	if err := VerifyBatchSignature(h, ed25519.PublicKey("short"), sig); !errors.Is(err, ErrBatchSignatureInvalid) {
		t.Errorf("short key: err = %v", err)
	}
	if err := VerifyBatchSignature(h, pub, []byte("short")); !errors.Is(err, ErrBatchSignatureInvalid) {
		t.Errorf("short signature: err = %v", err)
	}
}

func sha256Of(v map[string]any) ([]byte, error) {
	b, err := canonical.Marshal(v)
	if err != nil {
		return nil, err
	}
	d := sha256.Sum256(b)
	return d[:], nil
}

func hexString(b []byte) string { return hex.EncodeToString(b) }

func keyPair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func digestOf(t *testing.T, h head.Head) []byte {
	t.Helper()
	d, err := h.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The batch secret is part of the readings document the head binds: a body without it, or with it in another spelling,
// is refused MALFORMED_PAYLOAD (A2 §3.1), and changing it changes readings_hash and every leaf.
func TestTheBatchSecretIsRequiredAndBoundByTheHead(t *testing.T) {
	for _, bad := range []string{"", strings.Repeat("0A", 32), strings.Repeat("0a", 31)} {
		b := goldenBatch(t)
		b.BatchSecret = bad
		if err := Validate(b); !errors.Is(err, ErrMalformedPayload) {
			t.Errorf("batch secret %q: err = %v, want MALFORMED_PAYLOAD", bad, err)
		}
	}
	a := vectorHead(t)
	b := goldenBatch(t)
	b.BatchSecret = strings.Repeat("ff", 32)
	other, err := BuildHead(b, head.KindRead, "testnet")
	if err != nil {
		t.Fatal(err)
	}
	if other.ReadingsHash == a.ReadingsHash || other.HoursRoot == a.HoursRoot {
		t.Fatal("another batch secret left readings_hash or hours_root unchanged")
	}
}

// A batch secret is 256 bits from the system's cryptographic random source, drawn afresh each time (A2 §3.1):
// well formed, and never the same twice.
func TestABatchSecretIsDrawnFreshFromTheRandomSource(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		s, err := NewBatchSecret()
		if err != nil || head.CheckSecret(s) != nil || seen[s] {
			t.Fatalf("draw %d: %q %v (repeated %v)", i, s, err, seen[s])
		}
		seen[s] = true
	}
}

// The door's retry identity leaves the secret out (A4 §5.1): one readings document under two secrets has two
// readings hashes and one retry hash; any other change moves the retry hash.
func TestTheRetryHashIsTheReadingsWithoutTheirSecret(t *testing.T) {
	a := goldenBatch(t)
	b := a
	b.BatchSecret = strings.Repeat("e4", 32)
	ra, errA := RetryHash(a)
	rb, errB := RetryHash(b)
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	ha, errA := ReadingsHash(a)
	hb, errB := ReadingsHash(b)
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	if ra != rb || ha == hb || ra == ha {
		t.Fatalf("retry %s / %s, readings %s / %s", ra, rb, ha, hb)
	}
	c := a
	c.Readings = append([]Reading(nil), a.Readings...)
	c.Readings[0].Wh, c.Readings[1].Wh = 1801, 1899
	if rc, err := RetryHash(c); err != nil || rc == ra {
		t.Fatal("another reading left the retry hash unchanged")
	}
	doc, err := retryDocument(a)
	if err != nil || strings.Contains(string(doc), "batch_secret") {
		t.Fatalf("the retry document carries the secret: %s", doc)
	}
}

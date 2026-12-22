package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testCA is a certificate authority made for one test: the stand-in for the operator CA and for the door's own.
type testCA struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true,
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{t: t, cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// leaf issues a certificate for cn, valid over [notBefore, notAfter], and returns it with its key, PEM-encoded.
func (ca *testCA) leaf(cn string, notBefore, notAfter time.Time, server bool) (certPEM, keyPEM []byte) {
	ca.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		ca.t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		ca.t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: cn}, NotBefore: notBefore,
		NotAfter: notAfter, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	if server {
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		ca.t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		ca.t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

// tlsDoor is a listener that requires and verifies a client certificate, as the meter door's does (A4 §1.2): it
// answers a post 202 and any GET 200 with an empty device map. revoked, when set, refuses that client CN in
// VerifyConnection, as the door's CRL check does.
func tlsDoor(t *testing.T, doorCA, operatorCA *testCA, revoked string) (*httptest.Server, *int) {
	t.Helper()
	requests := 0
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusAccepted)
			if _, err := w.Write([]byte(`{"ingest_batch_id":"00000000-0000-4000-8000-000000000001","status":"PENDING"}`)); err != nil {
				t.Error(err)
			}
			return
		}
		if _, err := w.Write([]byte(`{"data":[],"next_cursor":null}`)); err != nil {
			t.Error(err)
		}
	}))
	certPEM, keyPEM := doorCA.leaf("door", time.Now().Add(-time.Hour), time.Now().Add(time.Hour), true)
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	clients := x509.NewCertPool()
	clients.AddCert(operatorCA.cert)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs: clients, MinVersion: tls.VersionTLS12,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if revoked != "" && len(cs.PeerCertificates) > 0 && cs.PeerCertificates[0].Subject.CommonName == revoked {
				return errors.New("the client certificate is revoked")
			}
			return nil
		}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &requests
}

// writeFiles writes each named PEM under dir and returns the paths in the same order.
func writeFiles(t *testing.T, dir string, files map[string][]byte, names ...string) []string {
	t.Helper()
	out := make([]string, 0, len(names))
	for _, n := range names {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, files[n], 0o600); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// A TLS HANDSHAKE EITHER END REFUSED IS NOT A TRANSIENT FAULT (A4 §5.5, decision-log E365). Against a real listener
// that requires a client certificate: a certificate of another CA, an expired one and a revoked one are refused by the
// door with a TLS alert, and a door whose certificate the gateway's CA bundle does not sign is refused by the gateway.
// None heals with time, so none may be retried into a success on the unit. A door that is simply not there stays
// transient, and a good certificate is answered — the known-positive that proves the listener serves.
func TestARefusedTLSHandshakeIsNotTransient(t *testing.T) {
	doorCA, operatorCA, otherCA := newTestCA(t, "door CA"), newTestCA(t, "operator CA"), newTestCA(t, "another CA")
	srv, requests := tlsDoor(t, doorCA, operatorCA, "OP-EG-REVOKED")
	now := time.Now()
	dir := t.TempDir()
	client := func(name string, ca *testCA, cn string, notAfter time.Time, bundle *testCA) *http.Client {
		t.Helper()
		certPEM, keyPEM := ca.leaf(cn, now.Add(-2*time.Hour), notAfter, false)
		sub := filepath.Join(dir, name)
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		p := writeFiles(t, sub, map[string][]byte{"ca.crt": bundle.pem, "client.crt": certPEM, "client.key": keyPEM},
			"ca.crt", "client.crt", "client.key")
		c, _, err := mtlsClient(p[0], p[1], p[2])
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	url := srv.URL + doorPath

	good := post(client("good", operatorCA, "OP-EG-0001", now.Add(time.Hour), doorCA), url, []byte(`{}`))
	if good.transportErr != nil || good.status != http.StatusAccepted || *requests != 1 {
		t.Fatalf("a good certificate was answered %d %v after %d request(s), want 202: the listener under test does "+
			"not serve", good.status, good.transportErr, *requests)
	}
	for name, c := range map[string]*http.Client{
		"a certificate of another CA": client("other", otherCA, "OP-EG-0001", now.Add(time.Hour), doorCA),
		"an expired certificate":      client("expired", operatorCA, "OP-EG-0001", now.Add(-time.Hour), doorCA),
		"a revoked certificate":       client("revoked", operatorCA, "OP-EG-REVOKED", now.Add(time.Hour), doorCA),
		"a door of another CA":        client("door", operatorCA, "OP-EG-0001", now.Add(time.Hour), otherCA),
	} {
		// More than once: the alert must be read as one however the handshake and the first write interleave.
		for i := 0; i < 5; i++ {
			a := post(c, url, []byte(`{}`))
			if a.transportErr == nil {
				t.Fatalf("%s: answered %d, want the handshake refused", name, a.status)
			}
			if !tlsRefusal(a.transportErr) || a.transient() {
				t.Fatalf("%s: %v is read as transient: retried each pass it would report success on the unit", name, a.transportErr)
			}
			if _, _, err := httpSchemeGet(c)(srv.URL + deviceMapPath); !tlsRefusal(err) {
				t.Fatalf("%s: the map read's %v is not read as a refused handshake", name, err)
			}
		}
	}
	if *requests != 1 {
		t.Fatalf("the listener served %d request(s), want only the good certificate's", *requests)
	}

	// Nothing listening: no answer at all, which a retry can change.
	gone := srv.URL
	srv.Close()
	a := post(client("gone", operatorCA, "OP-EG-0001", now.Add(time.Hour), doorCA), gone+doorPath, []byte(`{}`))
	if a.transportErr == nil || tlsRefusal(a.transportErr) || !a.transient() {
		t.Fatalf("a door that is not listening answered %v, want a transient fault", a.transportErr)
	}
}

// tlsRun is a run whose posts and listener reads go over the gateway's real mTLS client to a real listener.
func tlsRun(t *testing.T, r *rig, srv *httptest.Server, paths []string, extra ...string) (int, error) {
	t.Helper()
	args := []string{"-operator", "OP-EG-0001", "-state-dir", filepath.Join(r.dir, "state"), "-network", "testnet",
		"-schemes-url", "https://api.registry.test/v1/public/schemes", "-key-file", r.key, "-key-custody", "operator",
		"-period", "hour", "-url", srv.URL + doorPath, "-ca", paths[0], "-cert", paths[1], "-cert-key", paths[2]}
	return run(append(args, extra...), deps{
		now:    func() time.Time { return r.now },
		sleep:  func(d time.Duration) { r.slept = append(r.slept, d) },
		getenv: func(k string) string { return r.env[k] },
		log:    &r.log,
		schemes: func(string) (int, []byte, error) {
			r.scheme.gets++
			return r.scheme.status, []byte(r.scheme.body), r.scheme.err
		},
	})
}

// A RUN WHOSE CERTIFICATE THE DOOR REFUSES ENDS AS A FAULT, NEVER AS A TRANSIENT (A4 §5.5): exit 1 on the post, with
// no retry and the period journalled UNEXPECTED so the next run sends it again, and exit 1 on the device-map read of a
// serial-keyed source. Exit 3 is a success on the unit, so either would otherwise report success every pass until the
// readings left the window.
func TestACertificateTheDoorRefusesEndsTheRunAsAFault(t *testing.T) {
	doorCA, operatorCA, otherCA := newTestCA(t, "door CA"), newTestCA(t, "operator CA"), newTestCA(t, "another CA")
	srv, requests := tlsDoor(t, doorCA, operatorCA, "")
	r := newRig(t)
	r.env = map[string]string{}
	r.now = day4.Add(2*time.Hour + 5*time.Minute)
	// The certificate's own dates are judged by the run's clock at the start, so they span it and the wall's.
	certPEM, keyPEM := otherCA.leaf("OP-EG-0001", r.now.Add(-time.Hour), time.Now().Add(90*24*time.Hour), false)
	paths := writeFiles(t, r.dir, map[string][]byte{"ca.crt": doorCA.pem, "client.crt": certPEM, "client.key": keyPEM},
		"ca.crt", "client.crt", "client.key")
	export := r.writeExport("a.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", day4, 2, 5000))
	code, err := tlsRun(t, r, srv, paths, "-source", "file", "-file", export)
	if code != exitFault || err == nil || !strings.Contains(err.Error(), "TLS handshake") {
		t.Fatalf("the post answered %d %v, want exit 1 naming the handshake\n%s", code, err, r.log.String())
	}
	if len(r.slept) != 0 {
		t.Fatalf("the refused handshake was retried %d time(s), want none", len(r.slept))
	}
	j := r.journal()
	if len(j) != 1 || j[0].Outcome != outcomeUnexpected || j[0].Attempts != 1 || j[0].Detail == "" {
		t.Fatalf("the journal holds %+v, want one UNEXPECTED entry with the handshake's error", j)
	}

	// A serial-keyed source: the map read meets the same refusal first.
	r2 := newRig(t)
	r2.env = map[string]string{}
	r2.now = r.now
	paths2 := writeFiles(t, r2.dir, map[string][]byte{"ca.crt": doorCA.pem, "client.crt": certPEM, "client.key": keyPEM},
		"ca.crt", "client.crt", "client.key")
	export2 := r2.writeExport("a.csv", fileSerialHeader, hourRows("SN-1", "EXPORT", day4, 2, 5000))
	code, err = tlsRun(t, r2, srv, paths2, "-source", "file", "-file", export2, "-device-map-url", srv.URL+deviceMapPath)
	if code != exitFault || err == nil || !strings.Contains(err.Error(), "TLS handshake") {
		t.Fatalf("the map read answered %d %v, want exit 1 naming the handshake", code, err)
	}
	if *requests != 0 {
		t.Fatalf("the listener served %d request(s) to a certificate it does not trust", *requests)
	}
}

// THE START JUDGES THE CLIENT CERTIFICATE (A4 §5.5, decision-log E365): one that has expired, or whose CN is not
// -operator, ends the run exit 1 before anything is read, signed or sent; one inside thirty days of its expiry is
// warned of at every start and the run goes on.
func TestTheStartJudgesTheClientCertificate(t *testing.T) {
	doorCA, operatorCA := newTestCA(t, "door CA"), newTestCA(t, "operator CA")
	srv, requests := tlsDoor(t, doorCA, operatorCA, "")
	wall := time.Now()
	for _, c := range []struct {
		name, cn   string
		life       time.Duration // from the run's clock to NotAfter
		wantCode   int
		wantErr    string
		wantWarn   bool
		wantServed bool
	}{
		{"expired", "OP-EG-0001", -time.Minute, exitFault, "expired at", false, false},
		{"another operator's", "OP-EG-0002", 90 * 24 * time.Hour, exitFault, `is not the client certificate's CN "OP-EG-0002"`, false, false},
		{"near its expiry", "OP-EG-0001", 29 * 24 * time.Hour, exitOK, "", true, true},
		{"good", "OP-EG-0001", 31 * 24 * time.Hour, exitOK, "", false, true},
	} {
		r := newRig(t)
		r.env = map[string]string{}
		// The run's clock is the wall's, so the listener's own verification agrees with the start's.
		r.now = wall
		certPEM, keyPEM := operatorCA.leaf(c.cn, wall.Add(-time.Hour), wall.Add(c.life), false)
		paths := writeFiles(t, r.dir, map[string][]byte{"ca.crt": doorCA.pem, "client.crt": certPEM, "client.key": keyPEM},
			"ca.crt", "client.crt", "client.key")
		first := wall.UTC().Truncate(time.Hour).Add(-2 * time.Hour)
		export := r.writeExport("a.csv", fileHeader, hourRows("EG-0005-F01-M01", "EXPORT", first, 1, 5000))
		before := *requests
		code, err := tlsRun(t, r, srv, paths, "-source", "file", "-file", export)
		if code != c.wantCode || (c.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: answered %d %v, want %d %q\n%s", c.name, code, err, c.wantCode, c.wantErr, r.log.String())
			continue
		}
		if warned := strings.Contains(r.log.String(), "the client certificate expires at"); warned != c.wantWarn {
			t.Errorf("%s: warned of the expiry = %v, want %v\n%s", c.name, warned, c.wantWarn, r.log.String())
		}
		if served := *requests > before; served != c.wantServed {
			t.Errorf("%s: the listener served = %v, want %v", c.name, served, c.wantServed)
		}
		if !c.wantServed && r.scheme.gets != 0 {
			t.Errorf("%s: the scheme was read %d time(s) before the certificate was judged", c.name, r.scheme.gets)
		}
	}
}

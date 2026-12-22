package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/CarboniBank/green-connector/fixtures"
)

var updateBodies = flag.Bool("update", false, "rewrite the fixture bodies from this run's bodies")

// goldenSeed is the fixture operator's Ed25519 seed. A test value, published on purpose: it signs nothing anywhere.
const goldenSeed = "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100"

// goldenExport is the fixed input: one meter's hour at fifteen minutes with a flagged interval, and another meter's
// three hourly IMPORT readings, in Carboni's interchange CSV.
const goldenExport = fileHeader + "\n" +
	"EG-0005-F01-M01,EXPORT,2026-11-03T10:00:00Z,15,100,5100,\n" +
	"EG-0005-F01-M01,EXPORT,2026-11-03T10:15:00Z,15,110,5210,\n" +
	"EG-0005-F01-M01,EXPORT,2026-11-03T10:30:00Z,15,120,5330,ESTIMATED\n" +
	"EG-0005-F01-M01,EXPORT,2026-11-03T10:45:00Z,15,130,5460,CLOCK_DRIFT|TAMPER_EVENT\n" +
	"EG-0007-F01-M01,IMPORT,2026-11-03T08:00:00Z,60,40000,2000040000,\n" +
	"EG-0007-F01-M01,IMPORT,2026-11-03T09:00:00Z,60,41000,2000081000,\n" +
	"EG-0007-F01-M01,IMPORT,2026-11-03T10:00:00Z,60,0,2000081000,\n"

// THE BYTES THE GATEWAY SENDS ARE PINNED (A2 §3.1, A4 §5.1). From a fixed export, a fixed operator key and fixed batch
// secrets, the gateway posts exactly the bodies under fixtures/bodies — the readings document, the head and the
// signature, byte for byte — and journals the readings_hash and head digest the manifest states. A change to the
// canonical form, the head, the signed document or the body's shape fails here; the registry's tests feed the same
// files to its door. `go test ./cmd/gateway -run 'Golden' -update` rewrites them, and the diff is the review.
func TestTheGoldenBodies(t *testing.T) {
	pinBodies(t, "bodies", goldenExport, time.Date(2026, 11, 3, 11, 5, 0, 0, time.UTC),
		[]string{"import-0800-hourly.json", "import-0900-hourly.json", "export-1000-quarter-hourly-flagged.json",
			"import-1000-hourly-zero.json"}, "-period", "hour")
}

// pinBodies runs the gateway once over a fixed export at a fixed clock, under the fixture operator's key and fixed
// batch secrets, and holds the bodies it posts to the files of one fixture set, in the order posted, with the set's
// manifest. With -update it rewrites the set.
func pinBodies(t *testing.T, set, exportCSV string, now time.Time, names []string, period ...string) [][]byte {
	t.Helper()
	seed, err := hex.DecodeString(goldenSeed)
	if err != nil {
		t.Fatal(err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("the seed yields no Ed25519 public key")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "operator-ed25519")
	export := filepath.Join(dir, "export.csv")
	if err := os.WriteFile(key, []byte(goldenSeed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(export, []byte(exportCSV), 0o600); err != nil {
		t.Fatal(err)
	}
	door := newFakeDoor(t, pub)
	var bodies [][]byte
	var log bytes.Buffer
	secrets := 0
	code, err := run(append([]string{"-operator", "OP-EG-0001", "-state-dir", filepath.Join(dir, "state"), "-network", "testnet",
		"-schemes-url", "https://api.registry.test/v1/public/schemes", "-key-file", key, "-key-custody", "operator",
		"-source", "file", "-file", export}, period...),
		deps{
			now:    func() time.Time { return now },
			sleep:  func(time.Duration) {},
			getenv: func(string) string { return "" },
			log:    &log,
			post: func(body []byte) answer {
				bodies = append(bodies, append([]byte(nil), body...))
				return door.post(body)
			},
			schemes: func(string) (int, []byte, error) { return 200, []byte(schemesBody(30)), nil },
			get:     func(string) (int, []byte, error) { return 500, nil, nil }, // nothing is polled: the journal starts empty
			// The n-th send's secret is 32 bytes of 0xa0+n: fixed, and different for every send, as a secret must be.
			secret: func() (string, error) {
				secrets++
				return hex.EncodeToString(bytes.Repeat([]byte{byte(0xa0 + secrets)}, 32)), nil
			},
		})
	if code != exitOK || err != nil {
		t.Fatalf("the run answered %d %v\n%s", code, err, log.String())
	}
	if len(bodies) != len(names) {
		t.Fatalf("the run posted %d bodies, want %d: %v", len(bodies), len(names), door.periods)
	}
	man := fixtures.Manifest{Network: "testnet", OperatorID: "OP-EG-0001", OperatorPublicKey: hex.EncodeToString(pub)}
	for i, body := range bodies {
		_, h, _, err := decodeBody(body)
		if err != nil {
			t.Fatal(err)
		}
		dig, err := h.Digest()
		if err != nil {
			t.Fatal(err)
		}
		man.Bodies = append(man.Bodies, fixtures.Body{File: names[i], ReadingsHash: h.ReadingsHash, HeadDigest: hex.EncodeToString(dig[:])})
	}
	manifest, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	manifest = append(manifest, '\n')
	if *updateBodies {
		out := filepath.Join("..", "..", "fixtures", set)
		for i, body := range bodies {
			if err := os.WriteFile(filepath.Join(out, names[i]), body, 0o644); err != nil { //nolint:gosec // a published fixture
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(out, "manifest.json"), manifest, 0o644); err != nil { //nolint:gosec // a published fixture
			t.Fatal(err)
		}
		t.Logf("rewrote %d bodies and the manifest under %s", len(bodies), out)
		return bodies
	}
	for i, body := range bodies {
		want, err := fixtures.FS.ReadFile(set + "/" + names[i])
		if err != nil {
			t.Fatalf("%s: %v (run with -update to write it)", names[i], err)
		}
		if !bytes.Equal(body, want) {
			t.Errorf("%s: the gateway's body is no longer the pinned one\n got %s\nwant %s", names[i], body, want)
		}
	}
	want, err := fixtures.FS.ReadFile(set + "/manifest.json")
	if err != nil || !bytes.Equal(manifest, want) {
		t.Errorf("the manifest is no longer the pinned one (%v)\n got %s\nwant %s", err, manifest, want)
	}
	// Every file of the set is one the run produced: a stale body left behind would be fed to a door for nothing.
	entries, err := fixtures.FS.ReadDir(set)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(names)+1 {
		t.Errorf("fixtures/%s holds %d files, want the %d bodies and the manifest", set, len(entries), len(names))
	}
	// The journal states what the manifest states.
	for _, m := range man.Bodies {
		if !bytes.Contains(journalBytes(t, dir), []byte(fmt.Sprintf(`"readings_hash":%q`, m.ReadingsHash))) ||
			!bytes.Contains(journalBytes(t, dir), []byte(fmt.Sprintf(`"head_digest":%q`, m.HeadDigest))) {
			t.Errorf("%s: the journal does not state its readings_hash and head_digest", m.File)
		}
	}
	return bodies
}

func journalBytes(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "state", "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CarboniBank/green-connector/buildinfo"
	"github.com/CarboniBank/green-connector/normal"
	"github.com/CarboniBank/green-connector/opsign"
	"github.com/CarboniBank/green-verifier/multibase"
)

const mapURL = "https://ingest.registry.test:8443/v1/meter-devices"

// mapBody is one page of A4 §5.6's body.
func mapBody(next string, rows ...string) string {
	n := "null"
	if next != "" {
		n = `"` + next + `"`
	}
	return `{"data":[` + strings.Join(rows, ",") + `],"next_cursor":` + n + `}`
}

func mapRowJSON(device, serial, direction, acceptsFrom string) string {
	return `{"device_id":"` + device + `","physical_serial":"` + serial + `","direction":"` + direction +
		`","accepts_from":"` + acceptsFrom + `"}`
}

// SERIALS ARE COMPARED IN A1's ONE NORMAL FORM (A1 chk_dev_serial_normal): NFC, surrounding whitespace removed, ASCII
// letters upper-cased, and nothing else — a non-ASCII letter keeps its case.
func TestTheSerialNormalFormIsA1s(t *testing.T) {
	for in, want := range map[string]string{
		"sn-123":          "SN-123",
		"  SN-123\t":      "SN-123",
		"Sn-Inv-2025-41":  "SN-INV-2025-41",
		"cafe\u0301-1":    "CAF\u00e9-1", // decomposed é composed by NFC, and not upper-cased: it is not ASCII
		"stra\u00dfe":     "STRA\u00dfE",
		"SN-ALREADY-NORM": "SN-ALREADY-NORM",
		"":                "",
	} {
		if got := normal.Serial(in); got != want {
			t.Errorf("normal.Serial(%q) = %q, want %q", in, got, want)
		}
	}
}

// A SERIAL-KEYED SOURCE IS MAPPED TO THE LIVE REGISTRATION'S DEVICE CODE BEFORE SIGNING (A4 §5.5, §5.6; decision-log
// E350): an export naming the meter by a serial typed in lower case, with spaces, is read through the map the door's
// listener serves at the start of the run; the door sees only the device code, the journal records the serial, and
// the intervals before accepts_from — the plant before its registration — are dropped, counted and never refused.
func TestASerialKeyedSourceIsMappedBeforeSigning(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileSerialHeader,
		strings.ReplaceAll(hourRows(" sn-a1 ", "EXPORT", day4, 6, 5000), " sn-a1 ", " sn-a1 "))
	r.mapPages = []string{mapBody("", mapRowJSON("EG-0005-F01-M01", "SN-A1", "EXPORT", "2026-11-04T02:41:17Z"))}
	r.now = day4.Add(6*time.Hour + 5*time.Minute)
	code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL)
	if code != exitOK || err != nil {
		t.Fatalf("answered %d %v\n%s", code, err, r.log.String())
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 03:00..04:00,EG-0005-F01-M01/EXPORT 04:00..05:00,EG-0005-F01-M01/EXPORT 05:00..06:00" {
		t.Fatalf("the door saw %s, want the device code's hours from accepts_from on", got)
	}
	for _, e := range r.journal() {
		if e.Meter != "EG-0005-F01-M01" || e.MeterSerial != "SN-A1" {
			t.Fatalf("an entry journals meter %q serial %q", e.Meter, e.MeterSerial)
		}
	}
	if len(r.gets) != 1 || !strings.HasPrefix(r.gets[0], mapURL+"?") {
		t.Fatalf("the listener saw %v, want one map read", r.gets)
	}
	if !strings.Contains(r.log.String(), `"dropped":3`) {
		t.Errorf("the three intervals before accepts_from are not counted in the log:\n%s", r.log.String())
	}
	// Every run reads the map again.
	r.now = r.now.Add(time.Hour)
	if code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL); code != exitOK || err != nil {
		t.Fatalf("the second run: %d %v", code, err)
	}
	if n := strings.Count(strings.Join(r.gets, "\n"), deviceMapPath); n != 2 {
		t.Fatalf("the map was read %d time(s) over two runs, want once each", n)
	}
}

// A REUSED SERIAL RESOLVES ONLY TO ITS LIVE REGISTRATION (A4 §5.5, BR-DEV-02): the map names serial S as device B from
// noon; readings of S dated in its earlier life are not sent, and none is sent under B before B existed.
func TestAReusedSerialMapsOnlyToItsLiveRegistration(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileSerialHeader, hourRows("SN-REUSED", "IMPORT", day4, 24, 5000))
	r.mapPages = []string{mapBody("", mapRowJSON("EG-0009-F02-M03", "SN-REUSED", "BIDIRECTIONAL", "2026-11-04T12:00:00Z"))}
	r.now = day4.Add(24*time.Hour + 5*time.Minute)
	if code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL,
		"-period", "day", "-settle", "1h"); code != exitOK || err != nil {
		t.Fatalf("answered %d %v", code, err)
		return
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0009-F02-M03/IMPORT 12:00..00:00" {
		t.Fatalf("the door saw %s, want B's half day only", got)
	}
}

// WHAT THE MAP REFUSES AT THE SOURCE (A4 §5.5): a serial the map does not list, and a direction the registration does
// not admit, each refuse that serial's intervals — nothing of them is sent — while every other serial goes, and the run
// exits 2.
func TestAnUnmappedSerialOrDirectionIsRefusedAtTheSource(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileSerialHeader,
		hourRows("SN-OK", "EXPORT", day4, 2, 5000)+
			hourRows("SN-UNKNOWN", "EXPORT", day4, 2, 5000)+
			hourRows("SN-EXPORT-ONLY", "IMPORT", day4, 2, 5000))
	r.mapPages = []string{mapBody("",
		mapRowJSON("EG-0005-F01-M01", "SN-OK", "EXPORT", "2026-11-01T00:00:00Z"),
		mapRowJSON("EG-0005-F01-M02", "SN-EXPORT-ONLY", "EXPORT", "2026-11-01T00:00:00Z"))}
	r.now = day4.Add(2*time.Hour + 5*time.Minute)
	code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL)
	if code != exitRefused || err == nil {
		t.Fatalf("answered %d %v, want exit 2", code, err)
		return
	}
	for _, p := range r.door.periods {
		if !strings.HasPrefix(p, "EG-0005-F01-M01/EXPORT") {
			t.Fatalf("the door saw %s: a refused serial's interval was sent", p)
		}
	}
	if len(r.door.periods) != 2 {
		t.Fatalf("the door saw %v, want SN-OK's two hours", r.door.periods)
	}
	for _, want := range []string{"SN-UNKNOWN (EXPORT) is not in the device map", "SN-EXPORT-ONLY is EG-0005-F01-M02, registered EXPORT"} {
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("the log does not say %q:\n%s", want, r.log.String())
		}
	}
}

// A RUN THAT CANNOT READ THE MAP SENDS NOTHING (A4 §5.5, §5.6): no answer, 429 or 5xx is transient (exit 3); any other
// status, a body that is not §5.6's, a serial not in normal form, or a serial listed twice is a fault (exit 1). Nothing
// is posted, and no journal is opened.
func TestARunThatCannotReadTheMapSendsNothing(t *testing.T) {
	ok := mapRowJSON("EG-0005-F01-M01", "SN-A1", "EXPORT", "2026-11-01T00:00:00Z")
	for name, c := range map[string]struct {
		status int
		body   string
		err    error
		want   int
	}{
		"no answer":           {0, "", errors.New("connection refused"), exitTransient},
		"back-pressure":       {429, "", nil, exitTransient},
		"a server fault":      {503, "", nil, exitTransient},
		"forbidden":           {403, `{"error_code":"KYC_REQUIRED"}`, nil, exitFault},
		"not JSON":            {200, "<html>", nil, exitFault},
		"no data":             {200, `{"next_cursor":null}`, nil, exitFault},
		"a fifth member":      {200, mapBody("", strings.Replace(ok, `}`, `,"status":"ACTIVE"}`, 1)), nil, exitFault},
		"a member beside":     {200, `{"data":[],"next_cursor":null,"network":"testnet"}`, nil, exitFault},
		"a lower-case serial": {200, mapBody("", mapRowJSON("EG-0005-F01-M01", "sn-a1", "EXPORT", "2026-11-01T00:00:00Z")), nil, exitFault},
		"a serial twice": {200, mapBody("", ok, mapRowJSON("EG-0005-F01-M02", "SN-A1", "EXPORT", "2026-11-01T00:00:00Z")),
			nil, exitFault},
		"an unknown direction": {200, mapBody("", mapRowJSON("EG-0005-F01-M01", "SN-A1", "BOTH", "2026-11-01T00:00:00Z")), nil, exitFault},
		"no accepts_from":      {200, mapBody("", mapRowJSON("EG-0005-F01-M01", "SN-A1", "EXPORT", "")), nil, exitFault},
	} {
		r := newRig(t)
		r.env = map[string]string{}
		dir := r.writeExport("a.csv", fileSerialHeader, hourRows("SN-A1", "EXPORT", day4, 2, 5000))
		r.listener = func(string) (int, []byte, error) { return c.status, []byte(c.body), c.err }
		r.now = day4.Add(2*time.Hour + 5*time.Minute)
		code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL)
		if code != c.want || err == nil {
			t.Errorf("%s: answered %d %v, want exit %d", name, code, err, c.want)
		}
		if r.door.posts != 0 {
			t.Errorf("%s: %d post(s) with no map", name, r.door.posts)
		}
		if _, err := os.Stat(filepath.Join(r.dir, "state", "journal.jsonl")); err == nil {
			t.Errorf("%s: a journal was written with no map", name)
		}
	}
}

// THE MAP IS READ WHOLE, PAGE BY PAGE (A4 §1.6, §5.6): the gateway follows next_cursor to the last page at §1.6's
// maximum page size, and a cursor that repeats is a fault rather than a loop.
func TestTheMapIsReadPageByPage(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileSerialHeader, hourRows("SN-A1", "EXPORT", day4, 1, 5000)+hourRows("SN-B2", "EXPORT", day4, 1, 9000))
	r.mapPages = []string{
		mapBody("p1", mapRowJSON("EG-0005-F01-M01", "SN-A1", "EXPORT", "2026-11-01T00:00:00Z")),
		mapBody("", mapRowJSON("EG-0005-F01-M02", "SN-B2", "EXPORT", "2026-11-01T00:00:00Z")),
	}
	r.now = day4.Add(time.Hour + 5*time.Minute)
	if code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL); code != exitOK || err != nil {
		t.Fatalf("answered %d %v\n%s", code, err, r.log.String())
		return
	}
	if len(r.gets) != 2 || r.gets[0] != mapURL+"?limit=200" || r.gets[1] != mapURL+"?cursor=p1&limit=200" {
		t.Fatalf("the listener saw %v", r.gets)
	}
	if len(r.door.periods) != 2 {
		t.Fatalf("the door saw %v, want both meters", r.door.periods)
	}
	r2 := newRig(t)
	r2.env = map[string]string{}
	dir = r2.writeExport("a.csv", fileSerialHeader, hourRows("SN-A1", "EXPORT", day4, 1, 5000))
	r2.mapPages = []string{mapBody("p0"), mapBody("p0")}
	r2.now = r.now
	r2.listener = func(url string) (int, []byte, error) { return 200, []byte(mapBody("p0")), nil }
	if code, err := r2.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL); code != exitFault || err == nil {
		t.Fatalf("a repeating cursor answered %d %v, want exit 1", code, err)
	}
}

// THE MAP READ IS THE ROUTE ON THE DOOR'S LISTENER AND NOTHING ELSE, AND A SERIAL-KEYED SOURCE NEEDS IT (A4 §5.5):
// https and the exact path with no query; one source of the map, never two; a serial-keyed source with neither refuses
// the start.
func TestTheMapReadIsTheListenersRouteOnly(t *testing.T) {
	for _, bad := range []string{
		"http://ingest.test/v1/meter-devices", "https://ingest.test/v1/devices", "https://ingest.test/v1/meter-devices?limit=5",
		"https://u:p@ingest.test/v1/meter-devices", "https:///v1/meter-devices",
	} {
		if deviceMapURL(bad) == nil {
			t.Errorf("%s is admitted as the map read", bad)
		}
	}
	if err := deviceMapURL(mapURL); err != nil {
		t.Errorf("the map read is refused: %v", err)
	}
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileSerialHeader, hourRows("SN-A1", "EXPORT", day4, 1, 5000))
	r.now = day4.Add(time.Hour + 5*time.Minute)
	for name, args := range map[string][]string{
		"no map":    {},
		"two maps":  {"-device-map-url", mapURL, "-device-map", filepath.Join(r.dir, "map.csv")},
		"a bad url": {"-device-map-url", "https://ingest.test/v1/devices"},
	} {
		code, err := r.run(append([]string{"-source", "file", "-file", dir, "-key-custody", "operator"}, args...)...)
		if code != exitFault || err == nil || r.door.posts != 0 {
			t.Errorf("%s: answered %d %v with %d post(s), want exit 1 and nothing posted", name, code, err, r.door.posts)
		}
	}
	// A source keyed by device code needs no map and reads none.
	r2 := newRig(t)
	r2.now = time.Date(2026, 11, 3, 7, 10, 0, 0, time.UTC)
	if code, err := r2.run("-device-map-url", mapURL); code != exitOK || err != nil || len(r2.gets) != 0 {
		t.Fatalf("a device-code source: %d %v and %d GET(s), want the map not read", code, err, len(r2.gets))
	}
}

// A -device-map SNAPSHOT IS THE SAME ROWS (A4 §5.5): §5.6's body as served, or its CSV form as the console's download
// writes it; a page that is not the last is refused, as is a CSV with any other header.
func TestADeviceMapSnapshotIsTheSameRows(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, body := range map[string]string{
		"json": mapBody("", mapRowJSON("EG-0005-F01-M01", "SN-A1", "EXPORT", "2026-11-01T00:00:00Z")),
		"csv":  deviceMapFileHeader + "\nEG-0005-F01-M01,SN-A1,EXPORT,2026-11-01T00:00:00Z\n",
	} {
		m, err := readDeviceMapFile(write(name, body))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if row := m.bySerial["SN-A1"]; row.DeviceID != "EG-0005-F01-M01" || row.Direction != "EXPORT" ||
			!row.AcceptsFrom.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("%s: read %+v", name, row)
		}
	}
	for name, body := range map[string]string{
		"one page of several": mapBody("p1", mapRowJSON("EG-0005-F01-M01", "SN-A1", "EXPORT", "2026-11-01T00:00:00Z")),
		"another header":      "device,serial,direction,from\nEG-0005-F01-M01,SN-A1,EXPORT,2026-11-01T00:00:00Z\n",
		"a short row":         deviceMapFileHeader + "\nEG-0005-F01-M01,SN-A1,EXPORT\n",
		"a bad instant":       deviceMapFileHeader + "\nEG-0005-F01-M01,SN-A1,EXPORT,yesterday\n",
	} {
		if _, err := readDeviceMapFile(write(strings.ReplaceAll(name, " ", "-"), body)); err == nil {
			t.Errorf("%s: read, want a refusal", name)
		}
	}
	// And a run reads it in place of the route, with no GET on the listener.
	r := newRig(t)
	r.env = map[string]string{}
	exp := r.writeExport("a.csv", fileSerialHeader, hourRows("sn-a1", "EXPORT", day4, 1, 5000))
	r.now = day4.Add(time.Hour + 5*time.Minute)
	snap := write("snap.csv", deviceMapFileHeader+"\nEG-0005-F01-M01,SN-A1,EXPORT,2026-11-01T00:00:00Z\n")
	if code, err := r.run("-source", "file", "-file", exp, "-key-custody", "operator", "-device-map", snap, "-dry-run"); code != exitOK || err != nil || len(r.gets) != 0 {
		t.Fatalf("a dry run on a snapshot: %d %v, %d GET(s)", code, err, len(r.gets))
	}
	if !strings.Contains(r.log.String(), `"msg":"would send","series":"EG-0005-F01-M01/EXPORT","meter_serial":"SN-A1"`) {
		t.Fatalf("the dry run does not show the mapped batch:\n%s", r.log.String())
	}
}

// THE FILE SOURCE'S TWO HEADERS (A4 §5.5): meter_serial is read in normal form, so one meter spelt two ways is one
// series; a directory whose files carry both headers is refused, naming the files.
func TestTheFileSourceTakesTheSerialHeader(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.csv", fileSerialHeader+"\nsn-1,EXPORT,2026-11-04T00:00:00Z,60,100,5100,\n")
	write("b.csv", fileSerialHeader+"\n SN-1 ,EXPORT,2026-11-04T00:00:00Z,60,100,5100,\n")
	src, err := openFileSource(dir)
	if err != nil || !src.KeyedBySerial() || len(src.Series()) != 1 || src.Series()[0].Meter != "SN-1" {
		t.Fatalf("read %+v %v, want one serial-keyed series SN-1", src, err)
	}
	write("c.csv", fileHeader+"\nEG-0005-F01-M01,EXPORT,2026-11-04T00:00:00Z,60,100,5100,\n")
	if _, err := openFileSource(dir); err == nil || !strings.Contains(err.Error(), "c.csv") || !strings.Contains(err.Error(), "a.csv") {
		t.Fatalf("a directory mixing the headers: %v, want a refusal naming the files", err)
	}
}

// testProfile is an export profile for the seam's test: it reads the interchange CSV's serial form as a head-end's
// "native" export would be read.
type testProfile struct{}

func (testProfile) Open(path string) (Source, error) {
	src, err := openFileSource(path)
	if err != nil {
		return nil, err
	}
	src.bySerial = false // a profile's source goes through the map whatever it says
	return src, nil
}

// AN EXPORT PROFILE PLUGS INTO THE SAME MAP AND BATCH BUILDER (A4 §5.5, decision-log E350): registered under its name,
// it is a real source — no declaration, admitted on mainnet — its serials always pass through the device map, and an
// unknown source name lists the profiles built.
func TestAnExportProfilePlugsIntoTheMap(t *testing.T) {
	profiles["test-hes"] = testProfile{}
	defer delete(profiles, "test-hes")
	if _, err := gate("test-hes", "operator", "mainnet", func(string) string { return "" }); err != nil {
		t.Fatalf("a profile is refused on mainnet: %v", err)
	}
	if _, err := gate("nope", "operator", "testnet", func(string) string { return "" }); err == nil ||
		!strings.Contains(err.Error(), "test-hes") {
		t.Fatalf("an unknown source: %v, want the refusal to list the profiles", err)
	}
	r := newRig(t)
	r.env = map[string]string{}
	dir := r.writeExport("a.csv", fileSerialHeader, hourRows("SN-A1", "EXPORT", day4, 1, 5000))
	r.now = day4.Add(time.Hour + 5*time.Minute)
	if code, err := r.run("-source", "test-hes", "-file", dir, "-key-custody", "operator"); code != exitFault || err == nil {
		t.Fatalf("a profile with no map: %d %v, want exit 1", code, err)
	}
	r.mapPages = []string{mapBody("", mapRowJSON("EG-0005-F01-M01", "SN-A1", "EXPORT", "2026-11-01T00:00:00Z"))}
	if code, err := r.run("-source", "test-hes", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL); code != exitOK || err != nil {
		t.Fatalf("a profile through the map: %d %v\n%s", code, err, r.log.String())
	}
	if got := strings.Join(r.door.periods, ","); got != "EG-0005-F01-M01/EXPORT 00:00..01:00" {
		t.Fatalf("the door saw %s", got)
	}
}

// `gateway keygen` MAKES AN OPERATOR'S SEED ON ITS OWN HOST (A6 §1.4): mode 0600, never overwriting, the public key
// printed as A1 pins it and the seed never printed — and the gateway signs with the file under -key-custody operator.
func TestKeygenWritesASeedTheGatewaySignsWith(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "operator-seed")
	var stdout, stderr strings.Builder
	code, err := run([]string{"keygen", "-out", out}, deps{log: &stderr, stdout: &stdout})
	if code != exitOK || err != nil {
		t.Fatalf("keygen answered %d %v", code, err)
	}
	st, err := os.Stat(out)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the seed file: %v %v, want mode 0600", st, err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatalf("the file holds %q, want a hex seed", raw)
	}
	pub := multibase.Encode(ed25519.NewKeyFromSeed(seed)[32:])
	if strings.TrimSpace(stdout.String()) != "public_key "+pub {
		t.Fatalf("printed %q, want the public key %s", stdout.String(), pub)
	}
	if strings.Contains(stdout.String()+stderr.String(), strings.TrimSpace(string(raw))) {
		t.Fatal("keygen printed the seed")
	}
	if _, err := opsign.Open(opsign.Config{Mode: opsign.Operator, KeyFile: out, PublicKey: pub, Getenv: func(string) string { return "" }}); err != nil {
		t.Fatalf("the gateway's signer refuses keygen's file: %v", err)
	}
	if code, err := run([]string{"keygen", "-out", out}, deps{log: &stderr, stdout: &stdout}); code != exitFault || err == nil {
		t.Fatalf("a second keygen over the same file answered %d %v, want a refusal", code, err)
	}
	if code, err := run([]string{"keygen"}, deps{log: &stderr, stdout: &stdout}); code != exitFault || err == nil {
		t.Fatalf("keygen with no -out answered %d %v", code, err)
	}
}

// `gateway -version` PRINTS THE STAMPED COMMIT, AND AN UNSTAMPED BINARY SAYS SO AND EXITS 1 (decision-log E201).
func TestVersionPrintsTheStampedCommit(t *testing.T) {
	saved := buildinfo.Commit
	defer func() { buildinfo.Commit = saved }()
	var out strings.Builder
	buildinfo.Commit = ""
	if code, err := run([]string{"-version"}, deps{log: &out, stdout: &out}); code != exitFault || err == nil ||
		!strings.Contains(out.String(), "unstamped") {
		t.Fatalf("unstamped: %d %v %q", code, err, out.String())
	}
	out.Reset()
	buildinfo.Commit = "0123456789abcdef0123456789abcdef01234567"
	if code, err := run([]string{"-version"}, deps{log: &out, stdout: &out}); code != exitOK || err != nil ||
		out.String() != "gateway 0123456789abcdef0123456789abcdef01234567\n" {
		t.Fatalf("stamped: %d %v %q", code, err, out.String())
	}
}

// THE DROPPED-INTERVAL LINE COUNTS ONLY WHAT THE WINDOW COULD SEND (A4 §5.5): an interval older than the late-issuance
// window is not sent whatever the map says, so the count starts at the run's window floor, and once the last
// interval before accepts_from has left the window the line is not written at all.
func TestTheDroppedCountStartsAtTheWindowFloor(t *testing.T) {
	r := newRig(t)
	r.env = map[string]string{}
	r.scheme.body = schemesBody(2)
	acceptsFrom := day4.Add(60 * time.Hour)
	dir := r.writeExport("a.csv", fileSerialHeader, hourRows("SN-W1", "EXPORT", day4, 72, 5000))
	r.mapPages = []string{mapBody("", mapRowJSON("EG-0005-F01-M01", "SN-W1", "EXPORT", acceptsFrom.Format(time.RFC3339)))}
	// The window's floor at this clock is day4 + 25 h: of the 60 hourly intervals before accepts_from, 35 are inside it.
	r.now = day4.Add(72*time.Hour + 5*time.Minute)
	if code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL); code != exitOK || err != nil {
		t.Fatalf("answered %d %v\n%s", code, err, r.log.String())
		return
	}
	if n := strings.Count(r.log.String(), "intervals before accepts_from are not sent"); n != 1 {
		t.Fatalf("the dropped line was written %d time(s), want once for the one series:\n%s", n, r.log.String())
	}
	if !strings.Contains(r.log.String(), `"dropped":35`) {
		t.Fatalf("the dropped count is not the 35 in-window intervals:\n%s", r.log.String())
	}
	// Two days after accepts_from no interval before it is inside the window: the line is not written.
	r.log.Reset()
	r.now = acceptsFrom.Add(49 * time.Hour)
	if code, err := r.run("-source", "file", "-file", dir, "-key-custody", "operator", "-device-map-url", mapURL); code != exitOK || err != nil {
		t.Fatalf("the later run answered %d %v\n%s", code, err, r.log.String())
		return
	}
	if strings.Contains(r.log.String(), "intervals before accepts_from are not sent") {
		t.Fatalf("the dropped line is written for intervals the window holds no longer:\n%s", r.log.String())
	}
}

// failingSource is a serial-keyed source whose reads fail.
type failingSource struct{}

func (failingSource) Name() string        { return "file" }
func (failingSource) KeyedBySerial() bool { return true }
func (failingSource) Series() []Series    { return []Series{{Meter: "SN-F1", Direction: "EXPORT"}} }
func (failingSource) First(Series) (time.Time, bool, error) {
	return time.Time{}, false, errors.New("the export directory is unreadable")
}
func (failingSource) Intervals(Series, time.Time, time.Time) ([]Interval, error) {
	return nil, errors.New("the export directory is unreadable")
}

// A SOURCE THAT CANNOT BE READ IS A FAULT, NEVER AN EMPTY SOURCE: the mapped source's First carries the read's error,
// where taking it for "no interval" would skip the series silently.
func TestAMappedSourcesReadErrorIsNotAnEmptySource(t *testing.T) {
	m, err := newDeviceMap([]mapRow{{DeviceID: "EG-0005-F01-M01", Serial: "SN-F1", Direction: "EXPORT",
		AcceptsFrom: day4}}, mapURL)
	if err != nil {
		t.Fatal(err)
		return
	}
	ms, err := mapSource(failingSource{}, m)
	if err != nil {
		t.Fatal(err)
		return
	}
	if _, ok, err := ms.First(Series{Meter: "EG-0005-F01-M01", Direction: "EXPORT"}); err == nil || ok {
		t.Fatalf("First answered ok=%v err=%v, want the source's error", ok, err)
	}
}

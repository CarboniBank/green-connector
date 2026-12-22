// Package main — cmd/gateway: the metering gateway connector (A4 §5.5, decision-log E287, E349, E350).
//
// An operator's gateway reads interval readings from a SOURCE, builds the canonical batch per meter, direction and
// submission period exactly as A2 §3.1 and A4 §5.1 specify — through this module's batch package, the canonicalisation the door
// verifies with — signs it with the operator's key, posts it over mutual TLS to the meter door, and keeps a journal of
// what it sent and what the door answered.
//
// The submission period is `-period hour | 12h | day`, `day` by default, aligned to UTC (E349). Each run sends every
// SETTLED period the journal does not hold, oldest first, back to the late-issuance window (BR-DEV-04): a period is
// sent once its end plus 30 s has passed and either the source holds every interval of it or its end plus `-settle`
// has passed, so a missed run is backfilled by the next and a daily gateway does not anchor a day twice because it ran
// before the head-end's export landed. A transient fault is retried with backoff; a re-send is idempotent, because the
// same period carries the same readings under a fresh secret and the door answers it 200 with the original batch by
// the retry identity (A4 §5.1); a period longer than an hour refused on one of the six codes that judge one interval
// is sent again hour by hour, once; and an interval the source does not hold is never sent — the gateway fills no gap
// (00 §5.3). Each run first polls A4 §5.2 for the batches its journal holds PENDING.
//
// Sources: `file`, Carboni's interchange CSV (A4 §5.5), keyed by device code or by serial; an export profile, a
// head-end's own format (profile.go — none built yet); and `simulator`, the demo instance's live simulator — a named
// stand-in, refused on mainnet (E288). A serial-keyed source is mapped to device codes before signing, from the device
// map the registry serves at GET /v1/meter-devices (A4 §5.6) on the door's listener, read at the start of every run
// (E350).
//
// The window it backfills to is the scheme's, read from the registry's GET /v1/public/schemes at the start of every
// run, never configured here: the door judges every interval by that value (A4 §5.5). The same read states the
// registry's network, and a run whose -network is not that network sends nothing (decision-log E293).
//
// `gateway keygen -out FILE` makes an OPERATOR-custody operator's seed; `gateway csr -operator CODE -key-out FILE
// -csr-out FILE` makes the operator's mTLS client key and the request the operator CA signs (decision-log E353);
// `gateway -version` prints the stamped commit.
//
// Exit status: 0 every settled period sent or already held; 2 the door refused a batch, or the source refused an hour
// or a serial; 3 a transient fault outlasted its retries, or the scheme read or the device-map read went unanswered,
// and the rest is left for the next run; 1 anything else — an answer the door's contract does not give, a TLS
// handshake either end refused, a client certificate that has expired or does not name -operator, and a batch the
// journal holds that the registry no longer does, among it (decision-log E365).
package main

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/CarboniBank/green-connector/batch"
	"github.com/CarboniBank/green-connector/buildinfo"
	"github.com/CarboniBank/green-connector/opsign"
	"github.com/CarboniBank/green-connector/standin"
	"github.com/CarboniBank/green-verifier/head"
)

const (
	exitOK        = 0
	exitFault     = 1
	exitRefused   = 2
	exitTransient = 3
)

// The custody of the key the gateway signs with (A6 §1.4, decision-log E303): the operator's own seed (OPERATOR custody),
// a CARBONI-custody operator's own Transit key, or that key's development stand-in. The opsign package holds the three.
const (
	custodyOperator = opsign.Operator
	custodyTransit  = opsign.Transit
	custodyDev      = opsign.Dev
)

// windowMargin keeps the oldest hour a run sends inside the door's late-issuance floor for the length of the run.
const windowMargin = 10 * time.Minute

// splitCodes are the refusals that judge ONE interval and refuse the whole batch for it, so a batch longer than an hour
// refused on one is sent again hour by hour, once, in the same run (A4 §5.5, decision-log E349, E366). Every other
// refusal judges the registration, the signature or the whole span, is the same for every hour, and is not split.
var splitCodes = map[string]bool{
	"DEVICE_NOT_ACCREDITED":        true,
	"READING_CONFLICT":             true,
	"READING_ALREADY_SUBMITTED":    true,
	"READING_ALREADY_FINALIZED":    true,
	"READING_PAST_WINDOW":          true,
	"READING_BEFORE_COMMISSIONING": true,
}

func main() {
	code, err := run(os.Args[1:], deps{
		now: time.Now, sleep: time.Sleep, getenv: os.Getenv, log: os.Stderr, stdout: os.Stdout,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
	}
	os.Exit(code)
}

// deps are what a run reads from the world, so a test can hold the clock, the backoff and the door.
type deps struct {
	now    func() time.Time
	sleep  func(time.Duration)
	getenv func(string) string
	log    io.Writer
	stdout io.Writer
	// post overrides the mTLS door; nil posts over the client the flags configure.
	post func(body []byte) answer
	// get overrides the GETs on the door's listener — the device map (A4 §5.6) and the anchor status (§5.2); nil reads
	// over the same mTLS client the door is posted with.
	get schemeGet
	// schemes overrides the scheme read; nil reads -schemes-url over the system's roots.
	schemes schemeGet
	// secret overrides the batch secret's source; nil draws each from the operating system's CSPRNG (A4 §5.5). Only a
	// test that pins a body's bytes sets it.
	secret func() (string, error)
}

type gateway struct {
	src          Source
	j            *journal
	signer       opsign.Signer
	operator     string
	network      string // the registry's network, which every head names (A2 §3.1)
	post         func([]byte) answer
	get          schemeGet
	secret       func() (string, error) // nil draws from the operating system's CSPRNG
	doorURL      string
	log          *slog.Logger
	now          func() time.Time
	sleep        func(time.Duration)
	window       time.Duration
	period       time.Duration
	settle       time.Duration
	maxAttempts  int
	retryRefused bool
	dryRun       bool
}

type tally struct {
	held, duplicate, refused, split, transient, unexpected, sourceRefused, unsettled, wouldSend int
}

func run(args []string, d deps) (int, error) {
	if d.stdout == nil {
		d.stdout = d.log
	}
	if len(args) > 0 && args[0] == "keygen" {
		return keygen(args[1:], d.stdout, d.log)
	}
	if len(args) > 0 && args[0] == "csr" {
		return csr(args[1:], d.stdout, d.log)
	}
	fs := flag.NewFlagSet("gateway", flag.ContinueOnError)
	fs.SetOutput(d.log)
	var (
		source  = fs.String("source", "", "file | simulator | an export profile's name")
		file    = fs.String("file", "", "file source or export profile: the export (CSV, A4 §5.5), or a directory of them")
		simConf = fs.String("simulator-config", "", "simulator source: its meters, origin and registers (JSON)")
		period  = fs.String("period", "day", "the submission period, aligned to UTC: hour | 12h | day (A4 §5.5)")
		settle  = fs.Duration("settle", 0, "how long after a period's end to wait for its missing intervals before "+
			"sending the runs held: required for -period 12h and day, zero by default for hour (A4 §5.5)")
		deviceMapURLFlag = fs.String("device-map-url", "", "a serial-keyed source: the registry's GET /v1/meter-devices on "+
			"the door's listener, read over mTLS at the start of every run (A4 §5.6)")
		deviceMapFile = fs.String("device-map", "", "a serial-keyed source: a snapshot of the device map (A4 §5.6's body, "+
			"or its CSV form), for a dry run or a host that cannot reach the listener")
		// THE SEED IS NAMED BY ITS FILE, never passed as an argument: a command line is what `ps` shows.
		keyFile      = fs.String("key-file", "", "-key-custody operator: the operator's Ed25519 seed, hex, as `gateway keygen` writes it")
		custody      = fs.String("key-custody", "", "operator | transit | dev — who holds the key (A6 §1.4)")
		publicKey    = fs.String("public-key", "", "the operator's registered key (multibase z… or hex): every signature is verified under it before it is sent")
		signingRef   = fs.String("signing-key-ref", "", "-key-custody transit: the Transit key at its pinned version, vault-transit:<instance>/<mount>/<key>#v<n>")
		vaultAddr    = fs.String("vault-addr", "", "-key-custody transit: the Vault instance's address")
		roleIDFile   = fs.String("vault-role-id-file", "", "-key-custody transit: the gateway's AppRole role_id, a file")
		secretIDFile = fs.String("vault-secret-id-file", "", "-key-custody transit: the gateway's AppRole secret_id, a file")
		vaultCAFile  = fs.String("vault-ca-file", "", "-key-custody transit: the PEM bundle the Vault certificate chains to")
		operator     = fs.String("operator", "", "the operator's entity_code; must equal the client certificate's CN")
		url          = fs.String("url", "https://127.0.0.1:8443/v1/meter-batches", "the meter door")
		schemes      = fs.String("schemes-url", "", "the registry's GET /v1/public/schemes, which states the late-issuance window (A4 §4.5)")
		caFile       = fs.String("ca", "", "the CA bundle that signed the door's certificate")
		certFile     = fs.String("cert", "", "the operator's client certificate")
		certKey      = fs.String("cert-key", "", "the operator's client certificate key")
		stateDir     = fs.String("state-dir", "", "the directory holding the journal of what was sent and answered")
		network      = fs.String("network", "", "the registry's network (mainnet refuses every stand-in)")
		maxAttempts  = fs.Int("max-attempts", 5, "posts per batch before a transient fault is left for the next run")
		retryRefused = fs.Bool("retry-refused", false, "re-send the periods the door refused, once their cause is cured")
		dryRun       = fs.Bool("dry-run", false, "print what would be sent; sign nothing, post nothing and journal nothing")
		version      = fs.Bool("version", false, "print the commit this binary was built from, and exit")
	)
	if err := fs.Parse(args); err != nil {
		return exitFault, err
	}
	// The flag package stops at the first argument that is not a flag and drops every flag after it: `-retry-refused
	// false -dry-run` would post for real. A run with a stray argument is refused, naming it.
	if fs.NArg() != 0 {
		return exitFault, fmt.Errorf("unexpected argument %q: every flag after it would be ignored (a boolean flag takes "+
			"no separate value: write -dry-run or -dry-run=false)", fs.Arg(0))
	}
	if *version {
		return printVersion(d.stdout)
	}
	logger := slog.New(slog.NewJSONHandler(d.log, nil))
	if err := meterDoor(*url); err != nil {
		return exitFault, err
	}
	if err := schemesURL(*schemes); err != nil {
		return exitFault, err
	}
	decl, err := gate(*source, *custody, *network, d.getenv)
	if err != nil {
		return exitFault, err
	}
	periodLen, err := parsePeriod(*period)
	if err != nil {
		return exitFault, err
	}
	settleStated := false
	fs.Visit(func(f *flag.Flag) { settleStated = settleStated || f.Name == "settle" })
	settleLen, err := checkSettle(periodLen, *settle, settleStated)
	if err != nil {
		return exitFault, err
	}
	switch {
	case *operator == "":
		return exitFault, errors.New("-operator is required: the entity_code the client certificate names")
	case *maxAttempts < 1:
		return exitFault, fmt.Errorf("-max-attempts %d: want at least 1", *maxAttempts)
	case *deviceMapURLFlag != "" && *deviceMapFile != "":
		return exitFault, errors.New("-device-map-url and -device-map are two sources of one map: name one")
	}
	if *deviceMapURLFlag != "" {
		if err := deviceMapURL(*deviceMapURLFlag); err != nil {
			return exitFault, err
		}
	}

	var src Source
	switch p, isProfile := profiles[*source]; {
	case *source == "file" || isProfile:
		if *file == "" {
			return exitFault, fmt.Errorf("-file is required for the %s source", *source)
		}
		if isProfile {
			src, err = p.Open(*file)
		} else {
			src, err = openFileSource(*file)
		}
		if err != nil {
			return exitFault, err
		}
	case *source == "simulator":
		if *simConf == "" {
			return exitFault, errors.New("-simulator-config is required for the simulator source")
		}
		if src, err = openSimulator(*simConf); err != nil {
			return exitFault, err
		}
	}
	_, isProfile := profiles[*source]
	needsMap := isProfile || isSerialKeyed(src)
	if needsMap && *deviceMapURLFlag == "" && *deviceMapFile == "" {
		return exitFault, fmt.Errorf("the %s source names meters by serial: -device-map-url is required, or a "+
			"-device-map snapshot (A4 §5.5)", src.Name())
	}
	signer, err := opsign.Open(opsign.Config{Mode: *custody, KeyFile: *keyFile, PublicKey: *publicKey,
		SigningKeyRef: *signingRef, VaultAddr: *vaultAddr, RoleIDFile: *roleIDFile, SecretIDFile: *secretIDFile,
		CAFile: *vaultCAFile, Network: *network, Getenv: d.getenv})
	if err != nil {
		return exitFault, err
	}
	poster, getter := d.post, d.get
	if poster == nil || getter == nil {
		client, leaf, err := mtlsClient(*caFile, *certFile, *certKey)
		if err != nil {
			return exitFault, err
		}
		// The certificate is judged before anything is read or sent (A4 §5.5): one that does not name -operator, or
		// has expired, would be refused by the door for every batch, on every pass.
		warning, err := checkClientCert(leaf, *operator, d.now())
		if err != nil {
			return exitFault, err
		}
		if warning != "" {
			logger.Warn(warning, "not_after", leaf.NotAfter.UTC().Format(time.RFC3339), "cert", *certFile)
		}
		if poster == nil {
			poster = func(body []byte) answer { return post(client, *url, body) }
		}
		if getter == nil {
			getter = httpSchemeGet(client)
		}
	}

	// The window is the scheme's, read before anything is sent: a run that cannot read it sends nothing (A4 §5.5).
	get := d.schemes
	if get == nil {
		get = httpSchemeGet(defaultSchemeClient())
	}
	sch, err := readScheme(get, *schemes)
	if errors.Is(err, errSchemeTransient) {
		return exitTransient, fmt.Errorf("%w; nothing is sent, and the next run reads it again", err)
	}
	if err != nil {
		return exitFault, err
	}
	// The network is the registry's: the gate above judged the stand-ins by -network, so the run goes on only when the
	// registry states that same network (A4 §5.5; decision-log E293).
	if err := sameNetwork(*network, sch.network, *schemes); err != nil {
		return exitFault, err
	}
	windowDays := sch.windowDays
	if err := checkAgainstWindow(periodLen, settleLen, windowDays); err != nil {
		return exitFault, err
	}

	// The device map, read at the start of every run as the scheme is, before anything is sent (A4 §5.5, §5.6).
	mapFrom := "none"
	var mapped *mappedSource
	if needsMap {
		var m *deviceMap
		if *deviceMapFile != "" {
			mapFrom = *deviceMapFile
			m, err = readDeviceMapFile(*deviceMapFile)
		} else {
			mapFrom = *deviceMapURLFlag
			m, err = readDeviceMap(getter, *deviceMapURLFlag)
		}
		if errors.Is(err, errMapTransient) {
			return exitTransient, fmt.Errorf("%w; nothing is sent, and the next run reads it again", err)
		}
		if err != nil {
			return exitFault, err
		}
		if mapped, err = mapSource(src, m); err != nil {
			return exitFault, err
		}
		src = mapped
	} else if *deviceMapURLFlag != "" || *deviceMapFile != "" {
		mapFrom = "not read: the source names meters by device code"
	}

	logger.Info("metering gateway", "source", src.Name(), "key_custody", *custody, "operator", *operator,
		"door", *url, "network", *network, "period", periodName(periodLen), "settle", settleLen.String(),
		"window_days", windowDays, "window_from", *schemes, "device_map", mapFrom,
		"series", len(src.Series()), "dry_run", *dryRun)
	for _, s := range decl.StandIns() {
		logger.Warn("metering gateway downgraded: "+s+"; refused on mainnet (decision-log E288)", "network", *network)
	}

	g := &gateway{src: src, signer: signer, operator: *operator, network: strings.ToLower(*network), post: poster,
		get: getter, secret: d.secret, doorURL: *url, log: logger, now: d.now, sleep: d.sleep,
		window: time.Duration(windowDays) * 24 * time.Hour, period: periodLen, settle: settleLen,
		maxAttempts: *maxAttempts, retryRefused: *retryRefused, dryRun: *dryRun}
	// The journal's working index holds only what this run can ask about: nothing older than the window's floor is
	// sent or counted, so an entry that ended a day or more before it is read and not kept (journalMargin).
	j, err := openJournal(*stateDir, g.windowFloor(d.now().UTC()).Add(-journalMargin), logger)
	if err != nil {
		return exitFault, err
	}
	g.j = j
	code, err := g.runPass(mapped)
	if cerr := j.Close(); cerr != nil {
		return exitFault, errors.Join(err, fmt.Errorf("closing the journal: %w", cerr))
	}
	return code, err
}

// errNoBuildStamp is `-version` on a binary nobody stamped.
var errNoBuildStamp = errors.New("the binary carries no build stamp: it was built without the linker flag " +
	"-X github.com/CarboniBank/green-connector/buildinfo.Commit=<commit>, so it cannot say which code it is")

// printVersion is `-version`: the commit the release build stamped. An unstamped binary says so
// and exits 1, so no deploy reads the absence as a version (decision-log E201).
func printVersion(w io.Writer) (int, error) {
	if buildinfo.Commit == "" {
		if _, err := fmt.Fprintln(w, "gateway (unstamped)"); err != nil {
			return exitFault, err
		}
		return exitFault, errNoBuildStamp
	}
	if _, err := fmt.Fprintf(w, "gateway %s\n", buildinfo.Commit); err != nil {
		return exitFault, err
	}
	return exitOK, nil
}

// runPass is the run after the start: the anchor polls, the source's refusals through the map, then the pass.
func (g *gateway) runPass(mapped *mappedSource) (int, error) {
	var lost []entry
	if !g.dryRun {
		n, l, err := g.pollAnchors()
		if err != nil {
			return exitFault, err
		}
		if n > 0 {
			g.log.Info("anchor-status polls", "anchored", n)
		}
		lost = l
	}
	mapRefused := 0
	if mapped != nil {
		for _, r := range mapped.refused {
			mapRefused++
			g.log.Warn("the source's serial is refused; nothing of it is sent", "reason", r)
		}
		// Counted from the window's floor, the oldest instant this run could send: an interval older than that is not
		// sent whatever the map says, so the line stops once the last pre-registration interval leaves the window, and
		// it is written at most once per series per run.
		floor := g.windowFloor(g.now().UTC())
		for _, s := range mapped.series {
			n, err := mapped.Dropped(s, floor)
			if err != nil {
				return exitFault, err
			}
			if n > 0 {
				g.log.Warn("intervals before accepts_from are not sent: they belong to no live registration of the serial",
					"series", s.String(), "meter_serial", mapped.Serial(s), "accepts_from",
					mapped.rows[s].AcceptsFrom.Format(time.RFC3339), "dropped", n, "counted_from", floor.Format(time.RFC3339))
			}
		}
	}
	code, err := g.pass()
	if len(lost) > 0 {
		// The pass was finished first, so one lost batch holds back nothing else; the fault outranks the pass's own
		// status, a transient end (a success on the unit) among them.
		return exitFault, errors.Join(lostBatches(lost, g.doorURL), err)
	}
	if mapRefused > 0 && code == exitOK {
		return exitRefused, fmt.Errorf("%d serial(s) refused at the source — see the log", mapRefused)
	}
	return code, err
}

// lostBatches is the run's fault for the batches the journal holds accepted and the registry answered 404
// BATCH_NOT_FOUND for (A4 §5.5).
func lostBatches(lost []entry, door string) error {
	names := make([]string, 0, len(lost))
	for _, e := range lost {
		names = append(names, fmt.Sprintf("%s (%s/%s %s..%s)", e.IngestBatchID, e.Meter, e.Direction, e.PeriodStart, e.PeriodEnd))
	}
	return fmt.Errorf("the registry at %s no longer holds %d batch(es) it accepted: %s. Nothing is re-sent: a batch "+
		"that had anchored is restored from the registry's archive, never sent again. Report it to the registry's "+
		"operator (A4 §5.5)", door, len(lost), strings.Join(names, "; "))
}

// gate is the start's refusals: the source and the custody each match what the deployment declares, and mainnet admits
// no stand-in (A4 §5.5, A6 §1.4, decision-log E288, E303).
func gate(source, custody, network string, getenv func(string) string) (standin.GatewayDeclaration, error) {
	decl, err := standin.ReadGatewayDeclaration(getenv)
	if err != nil {
		return decl, err
	}
	if network == "" {
		return decl, errors.New("-network is required: mainnet admits neither the simulator nor the development operator signer")
	}
	_, isProfile := profiles[source]
	switch {
	case source == "simulator":
		if !decl.Simulator {
			return decl, fmt.Errorf("the simulator source is a stand-in, run only where the deployment declares it: "+
				"%s=simulator in its stand-ins file (decision-log E288)", standin.GatewaySourceVar)
		}
	case source == "file" || isProfile:
		if decl.Simulator {
			return decl, fmt.Errorf("%s=simulator is declared, but the source is %s: the declaration and the run "+
				"must agree, or /ready lists a stand-in that is not the one running", standin.GatewaySourceVar, source)
		}
	default:
		return decl, fmt.Errorf("-source %q: want file, simulator or an export profile (%s)", source, profileNames())
	}
	switch custody {
	case custodyDev:
		if !decl.DevKey {
			return decl, fmt.Errorf("-key-custody dev is a stand-in, run only where the deployment declares it: "+
				"%s=dev in its stand-ins file (A6 §1.4, decision-log E303)", standin.GatewayKeyVar)
		}
	case custodyOperator, custodyTransit:
		if decl.DevKey {
			return decl, fmt.Errorf("%s=dev is declared, but -key-custody is %s: the declaration and the run must agree",
				standin.GatewayKeyVar, custody)
		}
	default:
		return decl, fmt.Errorf("-key-custody %q: want operator, transit or dev (A6 §1.4)", custody)
	}
	if strings.EqualFold(network, "mainnet") {
		if r := decl.MainnetRefusals(); len(r) > 0 {
			return decl, fmt.Errorf("refused on mainnet: %s", strings.Join(r, "; "))
		}
	}
	return decl, nil
}

func profileNames() string {
	if len(profiles) == 0 {
		return "none is built"
	}
	var n []string
	for k := range profiles {
		n = append(n, k)
	}
	return strings.Join(n, ", ")
}

// pass submits every settled period the journal does not hold, from the window's floor to the last period whose end
// plus 30 s has passed, period by period and, within a period, meter by meter — so each meter's register abuts its
// previous batch's at the door (A4 §5.5). The first period may be partial, starting at the window's floor.
func (g *gateway) pass() (int, error) {
	now := g.now().UTC()
	firstHour := g.windowFloor(now)
	last := periodStart(now.Add(-settleMargin), g.period) // the end of the last period that may be sent
	series := g.src.Series()
	start := last
	for _, s := range series {
		f, ok, err := g.src.First(s)
		if err != nil {
			return exitFault, fmt.Errorf("reading %s's first interval: %w", s, err)
		}
		if ok {
			if h := f.Truncate(time.Hour); h.Before(start) {
				start = h
			}
		}
	}
	if start.Before(firstHour) {
		start = firstHour
	}
	var t tally
	for ps := periodStart(start, g.period); ps.Before(last); ps = ps.Add(g.period) {
		pe := ps.Add(g.period)
		lower := ps
		if lower.Before(start) {
			lower = start
		}
		for _, s := range series {
			ivs, err := g.src.Intervals(s, lower, pe)
			if err != nil {
				return exitFault, err
			}
			var todo []Interval
			for _, iv := range ivs {
				if !g.j.skip(s, iv.Start, g.retryRefused) {
					todo = append(todo, iv)
				}
			}
			if len(todo) == 0 {
				continue
			}
			settled, err := g.settled(s, ivs, lower, pe, now)
			if err != nil {
				return exitFault, err
			}
			if !settled {
				t.unsettled++
				g.log.Info("the period has not settled; it is sent once the source holds all of it, or at its end plus "+
					"-settle", "series", s.String(), "period_start", ps.Format(time.RFC3339),
					"settles_at", pe.Add(g.settle).Format(time.RFC3339))
				continue
			}
			rs, refusedHours, reasons, err := sourceRuns(todo)
			if err != nil {
				return exitFault, err
			}
			for i, h := range refusedHours {
				t.sourceRefused++
				// A WARN, never an ERROR: the page for a refused hour is the run's exit 2, which fails the unit
				// (carboni-green-alerts' timer-service alert); this line is what the page points the reader to.
				g.log.Warn("the source's hour is refused; nothing of it is sent", "series", s.String(),
					"hour", h.Format(time.RFC3339), "reason", reasons[i])
			}
			for _, r := range rs {
				if code, err := g.deliver(s, r, &t); code != exitOK {
					g.summary(t, start, last)
					return code, err
				}
			}
		}
	}
	g.summary(t, start, last)
	if t.refused > 0 || t.sourceRefused > 0 {
		return exitRefused, fmt.Errorf("%d batch(es) refused by the door, %d hour(s) refused at the source — see the "+
			"journal and the log", t.refused, t.sourceRefused)
	}
	return exitOK, nil
}

// windowFloor is the first whole hour a run at now may send: inside the door's late-issuance floor, with the margin
// that keeps it inside for the length of the run (BR-DEV-04).
func (g *gateway) windowFloor(now time.Time) time.Time {
	floor := now.Add(-g.window).Add(windowMargin)
	firstHour := floor.Truncate(time.Hour)
	if firstHour.Before(floor) {
		firstHour = firstHour.Add(time.Hour)
	}
	return firstHour
}

// settled is A4 §5.5's rule, past the 30 s the loop already holds: the source and the journal together account for
// every interval of the period from its first, or its end plus -settle has passed.
func (g *gateway) settled(s Series, ivs []Interval, lower, pe, now time.Time) (bool, error) {
	if !now.Before(pe.Add(g.settle)) {
		return true, nil
	}
	spans := g.j.spans(s, lower, pe)
	// The source cannot hold what precedes its first interval, so the period is judged from the earliest instant
	// anything is or was held — a meter's first period, or a source whose old files are gone — never from an instant
	// nothing could fill.
	earliest := pe
	f, ok, err := g.src.First(s)
	if err != nil {
		return false, fmt.Errorf("reading %s's first interval: %w", s, err)
	}
	if ok {
		earliest = f
	}
	for _, sp := range spans {
		if sp[0].Before(earliest) {
			earliest = sp[0]
		}
	}
	from := lower
	if earliest.After(from) {
		from = earliest
	}
	for _, iv := range ivs {
		spans = append(spans, [2]time.Time{iv.Start, iv.End()})
	}
	return covered(spans, from, pe), nil
}

// deliver sends one run and, when the door refuses a batch longer than an hour on one of the split codes, sends it
// again hour by hour, once (A4 §5.5, decision-log E349). exitOK means go on.
func (g *gateway) deliver(s Series, r []Interval, t *tally) (int, error) {
	e, err := g.send(s, r)
	if err != nil {
		return exitFault, err
	}
	switch e.Outcome {
	case outcomeHeld:
		t.held++
	case outcomeDuplicate:
		t.duplicate++
	case outcomeRefused:
		if !e.Split {
			t.refused++
			break
		}
		t.split++
		g.log.Warn("the batch is refused on a code that judges one interval; it is sent again hour by hour (A4 §5.5)",
			"series", s.String(), "period_start", e.PeriodStart, "period_end", e.PeriodEnd, "door_error_code", e.DoorCode)
		for _, h := range byHour(r) {
			if code, err := g.deliver(s, h, t); code != exitOK {
				return code, err
			}
		}
	case "":
		t.wouldSend++
	case outcomeTransient:
		t.transient++
		return exitTransient, fmt.Errorf("the door did not answer %s %s within %d attempts; the rest is left for the "+
			"next run", s, r[0].Start.Format(time.RFC3339), g.maxAttempts)
	case outcomeUnexpected:
		// No judgment on the bytes: something between the gateway and the door answered. The run stops as a fault,
		// which pages, and the next run sends the period again (A4 §5.5).
		t.unexpected++
		if e.HTTPStatus == 0 {
			return exitFault, fmt.Errorf("the TLS handshake with the door was refused sending %s %s, which no retry "+
				"cures — check the client certificate (expired, revoked, or not this operator CA's) and the CA bundle: "+
				"%s; nothing past it is sent, and the next run sends it again", s, r[0].Start.Format(time.RFC3339), e.Detail)
		}
		return exitFault, fmt.Errorf("%s %s was answered outside the door's contract; nothing past it is sent, and the "+
			"next run sends it again — see the journal and the log", s, r[0].Start.Format(time.RFC3339))
	}
	return exitOK, nil
}

// summary is the pass's one line, and beside it one WARN for each series whose journal still holds refused intervals
// inside the window: a refusal fails the unit once, on the run that met it, and every later run skips those intervals
// and exits 0, so without these lines nothing says they still wait for -retry-refused (A4 §5.5). The exit status is
// not theirs to change: an hour refused for good — one before its device's accreditation — stands until it leaves the
// window.
func (g *gateway) summary(t tally, from, to time.Time) {
	standing := 0
	for _, sr := range g.j.standing(g.windowFloor(g.now().UTC())) {
		standing += sr.intervals
		g.log.Warn("intervals the door refused are not sent again on their own: once the cause is cured, re-send them "+
			"with -retry-refused (A4 §5.5)", "series", sr.series.String(), "standing_refused", sr.intervals,
			"oldest", sr.oldest.Format(time.RFC3339), "door_error_code", sr.code)
	}
	g.log.Info("gateway pass", "from", from.Format(time.RFC3339), "to", to.Format(time.RFC3339), "held", t.held,
		"already_held", t.duplicate, "refused", t.refused, "split", t.split, "transient", t.transient,
		"unexpected", t.unexpected, "source_refused", t.sourceRefused, "unsettled", t.unsettled,
		"would_send", t.wouldSend, "standing_refused", standing)
}

// send builds, signs, posts and journals one contiguous run, and returns its journal entry; a dry run's entry has no
// outcome.
func (g *gateway) send(s Series, run []Interval) (entry, error) {
	first, lastIv := run[0], run[len(run)-1]
	b := batch.Batch{
		OperatorID: g.operator, DeviceID: s.Meter, Direction: s.Direction,
		IntervalMinutes: first.Minutes,
		PeriodStart:     first.Start, PeriodEnd: lastIv.End(),
		RegisterStartWh: first.RegisterEndWh - first.Wh, RegisterEndWh: lastIv.RegisterEndWh,
	}
	var total int64
	for _, iv := range run {
		b.Readings = append(b.Readings, batch.Reading{T: iv.Start, Wh: iv.Wh, Flags: iv.Flags})
		total += iv.Wh
	}
	// A fresh batch secret for this send, kept nowhere (A2 §3.1, A4 §5.5): the door recognises a re-send by its readings,
	// not by its secret, so a re-send after a lost answer or a lost journal draws another and is answered with the batch.
	draw := g.secret
	if draw == nil {
		draw = batch.NewBatchSecret
	}
	secret, err := draw()
	if err != nil {
		return entry{}, err
	}
	b.BatchSecret = secret
	// The operator signs the head the readings state (A2 §3.1): the span, the total, readings_hash and the salted hourly
	// root, for the registry's network, as a first reading.
	h, err := batch.BuildHead(b, head.KindRead, g.network)
	if err != nil {
		// What a source may state wrongly is refused where it is read, by file and line or by hour (A4 §5.5), so a head
		// that still cannot be built is this run's fault; it is named by its series and span.
		return entry{}, fmt.Errorf("building the head for %s %s..%s: %w", s, b.PeriodStart.Format(time.RFC3339),
			b.PeriodEnd.Format(time.RFC3339), err)
	}
	hash := h.ReadingsHash
	dig, err := h.Digest()
	if err != nil {
		return entry{}, err
	}
	e := entry{Meter: s.Meter, Direction: s.Direction, PeriodStart: b.PeriodStart.Format(time.RFC3339),
		PeriodEnd: b.PeriodEnd.Format(time.RFC3339), Period: periodName(g.period), IntervalMinutes: first.Minutes,
		Readings: len(run), TotalWh: total, ReadingsHash: hash, HeadDigest: hex.EncodeToString(dig[:])}
	if m, ok := g.src.(*mappedSource); ok {
		e.MeterSerial = m.Serial(s)
	}
	// A dry run stops before the key is used: a signature with no stored batch and no journal line is one the signing
	// reconciler cannot match, an incident under Transit custody (A6 §1.4). The digest it would sign is printed.
	if g.dryRun {
		g.log.Info("would send", "series", s.String(), "meter_serial", e.MeterSerial, "period_start", e.PeriodStart,
			"period_end", e.PeriodEnd, "readings", e.Readings, "total_wh", total, "readings_hash", hash,
			"head_digest", e.HeadDigest)
		return e, nil
	}
	payload, err := h.Payload()
	if err != nil {
		return entry{}, err
	}
	// The signature is verified under the operator's registered key before anything is sent (opsign): a Transit key at
	// the wrong version, or a seed that is not the registered one, ends the run as a fault and posts nothing.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	sig, err := g.signer.Sign(ctx, dig[:])
	cancel()
	if err != nil {
		return entry{}, fmt.Errorf("signing %s %s under -key-custody %s: %w", s, first.Start.Format(time.RFC3339), g.signer.Mode(), err)
	}
	body, err := json.Marshal(wireBody(b, payload, "ed25519:"+base64.StdEncoding.EncodeToString(sig)))
	if err != nil {
		return entry{}, err
	}
	var a answer
	for e.Attempts = 1; ; e.Attempts++ {
		a = g.post(body)
		if !a.transient() || e.Attempts >= g.maxAttempts {
			break
		}
		wait := backoff(e.Attempts)
		if a.status == http.StatusTooManyRequests && a.retryAfter > 0 {
			wait = min(a.retryAfter, 5*time.Minute)
		}
		g.log.Warn("the door did not take the batch; retrying", "series", s.String(), "period_start", e.PeriodStart,
			"attempt", e.Attempts, "http_status", a.status, "error", errText(a.transportErr), "wait", wait.String())
		g.sleep(wait)
	}
	e.At = g.now().UTC().Format(time.RFC3339)
	e.HTTPStatus, e.IngestBatchID, e.Status, e.DoorCode = a.status, a.ingestBatchID, a.batchStatus, a.errorCode
	switch {
	case a.transient():
		e.Outcome, e.Detail = outcomeTransient, errText(a.transportErr)
	case a.status == http.StatusOK:
		e.Outcome = outcomeDuplicate
	case a.status == http.StatusCreated || a.status == http.StatusAccepted:
		e.Outcome = outcomeHeld
	case a.status >= 400 && a.status < 500:
		e.Outcome = outcomeRefused
		// The hourly split (E349): a batch longer than an hour, refused on a code that judges one interval.
		e.Split = splitCodes[a.errorCode] && b.PeriodEnd.Sub(b.PeriodStart) > time.Hour
	default:
		// A TLS handshake either end refused has no status: its error is the entry's detail.
		e.Outcome, e.Detail = outcomeUnexpected, errText(a.transportErr)
	}
	if err := g.j.record(e); err != nil {
		return entry{}, err
	}
	// A refusal or a transient fault is a WARN: the page is the run's exit status, never a log line (A4 §5.5).
	level := slog.LevelInfo
	if e.Outcome == outcomeRefused || e.Outcome == outcomeTransient || e.Outcome == outcomeUnexpected {
		level = slog.LevelWarn
	}
	g.log.Log(context.Background(), level, "batch "+strings.ToLower(e.Outcome), "series", s.String(),
		"meter_serial", e.MeterSerial, "period_start", e.PeriodStart, "period_end", e.PeriodEnd, "readings", e.Readings,
		"total_wh", total, "http_status", e.HTTPStatus, "ingest_batch_id", e.IngestBatchID, "door_error_code", e.DoorCode,
		"split", e.Split, "attempts", e.Attempts)
	return e, nil
}

// backoff is the wait after the n-th failed attempt: one second, doubling, capped at a minute.
func backoff(n int) time.Duration {
	d := time.Second << (n - 1)
	if n > 7 || d > time.Minute {
		return time.Minute
	}
	return d
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

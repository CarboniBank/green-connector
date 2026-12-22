# The Carboni Green metering connector

This module is the operator's side of the Carboni Green **meter door**: the route a metering operator submits signed
interval readings to. It holds two things.

- **The reference gateway**, `cmd/gateway`. It reads interval readings from a source, builds one batch per meter,
  direction and period, signs it with the operator's key, posts it to the door over mutual TLS, and keeps a journal of
  what it sent and what the door answered.
- **The door's contract as code**: the canonical readings document, the operator-signed head, the arithmetic the door
  checks, the signature check and the quality rules. The registry imports these packages, so the bytes a gateway
  signs are judged by the same code that built them.

It imports the [open verifier](https://github.com/CarboniBank/green-verifier) and nothing else of Carboni's. It reads
no database.

## Who it is for

- **A metering operator** that wants to run the gateway as it is, beside its head-end system.
- **An integrator** building its own gateway. The `batch` package is the contract, and `fixtures/` holds signed bodies
  to test against.

## The door, in brief

A submission is one JSON body posted to `POST /v1/meter-batches` over mutual TLS (A4 §5.1). It names one meter, one
direction and one span of time, carries that span's interval readings and the meter's cumulative register at both
ends, and is signed by the operator's Ed25519 key.

- **What is signed** is the *head* (A2 §3.1): the meter, the direction, the span, the total energy, the network, and
  a Merkle root over one leaf per hour. The readings themselves are bound through `readings_hash`, the SHA-256 of
  their canonical document.
- **The canonical document** is defined in A2 §3.1 with a published golden vector. One rule missed and every
  signature is refused, so build it with `batch.ReadingsDocument` or test your own against
  `fixtures/vectors/readings.json`.
- **The door answers** `201` or `202` for a new batch, `200` for one it already holds, `429` and some `5xx` for a
  fault that passes, and a `4xx` with an `error_code` for a batch it refuses (A4 §5.3).
- **A re-send is safe.** The door recognises a batch it holds by its readings and answers `200` with the original.

## Formats this version speaks

| Format | Version or form | Held by |
|---|---|---|
| The operator-signed head a batch carries | `sv` 3 | `head.SV` of the open verifier |
| The interchange CSV, keyed by device code | `meter_id,direction,interval_start,interval_minutes,wh,register_end_wh,flags` | `fileHeader` |
| The interchange CSV, keyed by serial | `meter_serial,direction,interval_start,interval_minutes,wh,register_end_wh,flags` | `fileSerialHeader` |
| A saved device map, in CSV | `device_id,physical_serial,direction,accepts_from` | `deviceMapFileHeader` |

The batch body, the readings document and the door's answers are the ones described below and pinned by `fixtures/`. The interchange CSV's columns and rules are in
[docs/interchange-csv.md](docs/interchange-csv.md), with working files in [`examples/`](examples/).
`cmd/gateway/readme_formats_test.go` holds this table to the source.

### Tested against

This version was tested against Carboni Green's `main` branch at commit `715a8ce6`, with the open verifier at the
version `go.mod` names. Carboni Green has made no release yet, so no release number is given here.

## Working with Carboni

The steps a meter company takes to go live, in order:

1. **Get your operator code.** Carboni gives it at your admission, for example `OP-EG-0000`. It is `-operator`.
2. **Set up the signing key.** Run `gateway keygen -out FILE` and send Carboni the public key it prints. Skip this if
   Carboni holds your key.
3. **Get your client certificate.** Run `gateway csr -operator CODE -key-out FILE -csr-out FILE` and send Carboni the
   request. Carboni returns `client.crt` and `ca.crt`. The private key stays on your host.
4. **Note Carboni's addresses.** Carboni gives the ingest address (`-url`, `-device-map-url`) and the API address
   (`-schemes-url`), and the network name (`-network`).
5. **Write your export** as the [interchange CSV](docs/interchange-csv.md). Start from [`examples/`](examples/).
6. **Run once with `-dry-run`.** It reads everything and prints what it would send, but signs and sends nothing.
7. **Start the timer.** Run the gateway on a schedule, for example hourly. Each run sends what is due and exits.

The client certificate is the gateway's identity for *mutual TLS* (mTLS): both sides prove who they are with a
certificate before any data moves. A CSR (certificate signing request) is the file you send to get that certificate.

## Running the gateway

Build it from this repository:

```
go build -trimpath -ldflags "-X github.com/CarboniBank/green-connector/buildinfo.Commit=$(git rev-parse HEAD)" \
  -o gateway ./cmd/gateway
```

`gateway -version` prints that commit. A binary built without the flag says so and exits `1`.

One run is one pass: it sends every period that is due and exits. Run it from a timer. A typical pass:

```
gateway -source file -file /srv/head-end/exports \
  -period day -settle 6h \
  -operator OP-EG-0000 -public-key z6Mk… \
  -key-custody operator -key-file /path/to/operator-seed \
  -cert client.crt -cert-key client.key -ca ca.crt \
  -url https://ingest.example/v1/meter-batches \
  -device-map-url https://ingest.example/v1/meter-devices \
  -schemes-url https://api.example/v1/public/schemes \
  -network testnet -state-dir /var/lib/gateway
```

`gateway -h` lists every flag. `-dry-run` prints what would be sent and signs, posts and journals nothing.

**Before the first run:**

1. `gateway keygen -out FILE` makes the operator's signing seed and prints its public key, which the registry
   records at the operator's admission. Skip this where Carboni holds the key (below).
2. `gateway csr -operator CODE -key-out FILE -csr-out FILE` makes the mTLS client key and a certificate signing
   request. The registry's operator CA signs the request and returns the certificate and its own `ca.crt`. The
   private key never leaves the host.

### What a run does

The rules are A4 §5.5's, and the gateway follows them as written.

- **Periods.** `-period` is `hour`, `12h` or `day` (the default), aligned to UTC. A period is sent once its end plus
  30 seconds has passed and either the source holds every interval of it, or `-settle` has passed since its end.
  `-settle` is required for `12h` and `day`: set it to the time your head-end's export has landed by.
- **Backfill.** Each run sends every due period its journal does not hold, oldest first, back to the registry's
  late-issuance window. The window is read from the registry at the start of every run and is never configured.
- **The network.** The same read states the network the registry anchors to. A run whose `-network` differs sends
  nothing.
- **Gaps.** An interval the source does not hold is never sent, never estimated and never sent as zero. A period
  with a gap goes as the contiguous runs the source holds, and the missing interval is sent alone when it arrives.
- **Registers.** Each interval carries the meter's cumulative register. Where the register does not advance by the
  interval's energy, the gateway refuses that hour at the source and sends nothing of it.
- **Retries.** A fault that passes is retried with backoff, `-max-attempts` times, then left for the next run.
- **Refusals.** A batch the door refuses is recorded and not sent again on its own. A batch longer than an hour that
  is refused on a code judging a single interval is sent again hour by hour, once, so one bad hour does not hold back
  a day. `-retry-refused` sends refused periods again after their cause is cured.
- **The journal.** `journal.jsonl` under `-state-dir` records every batch sent, the door's answer, and later the
  batch's anchoring, which each run reads back from `GET /v1/meter-batches/{id}` (A4 §5.2). It is append-only.
- **The client certificate** is checked at the start: one that has expired, or whose CN is not `-operator`, ends the
  run before anything is signed. Within 30 days of its expiry every run warns.

### Sources

- **`file`** reads Carboni's interchange CSV: one file, or a directory of `*.csv` files. The header is exactly
  `meter_serial,direction,interval_start,interval_minutes,wh,register_end_wh,flags`, or the same with `meter_id` first
  for a source that already holds the registry's device codes. `interval_start` is RFC 3339 in UTC, `wh` and
  `register_end_wh` are whole watt-hours, and `flags` is `|`-separated or empty. `interval_minutes` is any length that
  divides 60: a ten-minute export is six rows an hour. A row the gateway cannot read refuses
  the source by file and line, before anything is signed. Write each export under a temporary name and rename it, so
  a half-written file is never read.
- **An export profile** reads a head-end's own export format. `cmd/gateway/profile.go` holds the interface and the
  rules a profile keeps. None is built yet.
- **`simulator`** produces readings from a configuration file. It is a stand-in for demonstrations and is refused
  against a mainnet registry.

This CSV is Carboni's interchange format. It is not a format any head-end system exports as it comes.

**Writing the CSV:** [docs/interchange-csv.md](docs/interchange-csv.md) is the field dictionary for a meter company's
engineer: every column, the file rules, the device map and the common mistakes. [`examples/`](examples/) holds an hourly
and a ten-minute export, a device-code-keyed one, and a saved device map for dry runs (in normal running the gateway fetches the map from Carboni). A test reads each through the gateway's
own readers.

### The device map

A head-end names a meter by its serial. The door names it by the device code of its registration. A source keyed by
serial is mapped before signing, from `GET /v1/meter-devices` (A4 §5.6), read over the same mutual TLS at the start of
every run. A serial the map does not list refuses that meter's intervals and the run exits `2`. `-device-map FILE`
reads a saved copy of the map instead, for a dry run.

### The signing key

`-key-custody` names who holds the operator's key (A6 §1.4), and the start refuses a run that does not match it.

| Custody | Where the key is | Flags |
|---|---|---|
| `operator` | A seed file on the operator's host | `-key-file` |
| `transit` | Carboni's Vault Transit, a key of the operator's own. The gateway holds no key material and may only ask for a signature. | `-signing-key-ref`, `-vault-addr`, `-vault-role-id-file`, `-vault-secret-id-file`, `-vault-ca-file` |
| `dev` | An environment variable. A development stand-in for `transit`, refused against a mainnet registry. | none |

Every signature is verified under `-public-key` before anything is sent.

Each batch also carries a 32-byte secret, from which the salt of every hourly leaf is derived. The gateway draws it
fresh from the operating system's random source for every send and keeps it nowhere.

### Exit status

| Status | Meaning |
|---|---|
| `0` | Every due period was sent or was already held. |
| `2` | The door refused a batch, or the source refused an hour or a serial. Someone should look. |
| `3` | A passing fault outlasted its retries. The next run takes up the rest. |
| `1` | Anything else: an answer the contract does not give, a refused TLS handshake, a client certificate the start refuses, a batch the registry no longer holds. |

## Packages

| Package | What it is |
|---|---|
| `batch` | The readings document and its hash, the operator-signed head, the door's arithmetic (`Validate`), the signature check, and the retry identity |
| `quality` | The quality rules a reading is judged by, with the Africa/Cairo zone data they use |
| `normal` | A meter serial's normal form |
| `window` | The reader of the late-issuance window in the registry's scheme parameters |
| `standin` | The declaration of a stand-in source or key, which the gateway and the registry both hold a run to |
| `opsign`, `keyref` | The signer under each key custody, and the Vault Transit key reference |
| `buildinfo` | The build stamp |
| `fixtures` | The golden vector and the signed door bodies, embedded for tests |
| `cmd/gateway` | The gateway |

The module depends on nothing of the registry's. `imports_test.go` holds that.

## Fixtures for your own gateway

`fixtures/vectors/readings.json` is A2 §3.1's golden vector: a batch, its canonical bytes and its hash.

`fixtures/bodies/` holds four complete door bodies, hourly and fifteen-minute, as an hourly gateway posts them.
`fixtures/bodies-ten-minute/` holds two from a head-end that exports ten-minute intervals, as a daily gateway posts
them: a UTC day of 144 intervals under a head of 24 hourly leaves, and one hour of six. Each set is signed with a test
key its `manifest.json` names, with each body's readings hash and head digest.

The gateway's tests rebuild every body byte for byte, and the registry's tests feed the same files to the door. A
gateway that builds the same bytes from the same readings, key and secrets has the contract right. The inputs are in
`cmd/gateway/golden_test.go` and `cmd/gateway/tenminute_test.go`.

## How this source cites its rules

Comments and tests cite the Carboni Green specification by identifier: `A4 §5.5`, `A2 §3.1`, `BR-DEV-06`, `ADR-014`,
`E349`. An identifier names one place in the specification, so a search for it finds every line of code that
implements the rule.

The specification is kept in the registry's repository, which is not published.
[SPEC-REFERENCES.md](SPEC-REFERENCES.md) lists every identifier this module cites, with one line saying what it
names. It is generated from the module's files and the specification, and a check in the registry's repository fails
when an identifier cited here does not resolve there or the list is out of date. `specrefs_test.go` holds the list to
the Go source from this side.

## Tests

```
go vet ./...
go test ./...
```

The tests make no network call.

## Security

Report a vulnerability privately through this repository's **Security** tab (*Report a vulnerability*). Do not open a
public issue for one. See [SECURITY.md](SECURITY.md).

## Licence

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).

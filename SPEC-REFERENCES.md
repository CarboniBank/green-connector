# Specification references

> Generated from this module's files and the Carboni Green specification — do not edit by hand. A change to what
> the module cites is followed by a regeneration in the registry's repository.

The comments, tests and documents of the metering connector (`github.com/CarboniBank/green-connector`) cite the Carboni Green
specification by identifier: `A4 §5.5`, `BR-GC-04`, `E349`, `ADR-009`, `#67`. An identifier names one place in the
specification, so the rule a line of code implements can be found from the code, and the code from the rule. The
specification is kept in the registry's own repository, which is not published. This file lists every identifier
this module cites, with one line saying what it names. Where a line here and the specification differ, the
specification governs.

## How to read an identifier

| Form | What it names |
|---|---|
| `A1` … `A6`, `00`, with `§n` | A section of one of the specification's documents, listed below under the document. A bare `§n` belongs to the document named before it. |
| ``A1 `name` `` | A table, column, constraint, trigger or function of the data model. |
| `BR-…` | A numbered rule of the requirements. Each is a rule the registry enforces. |
| `US-…` | A user story of the requirements: who does what, and what the registry answers. |
| `ADR-…` | A decision between alternatives, with the alternatives it rejected and why. |
| `E…` | A dated entry of the decision log: what was decided, in the order it was decided. |
| `#N` | A question whose answer belongs to someone outside engineering (the regulator, counsel, the company). Where code cites one, its behaviour is the documented default until the answer arrives. |

## 00 — Architecture and design: the source of truth the other documents build on

| Identifier | What it names |
|---|---|
| `00 §5.3` | Evidence tiers and readings |

## A1 — Data model: the schema, its constraints and the register of who writes each value

| Identifier | What it names |
|---|---|
| `A1 §3` | Entities, facilities, devices, measurement body |
| `` A1 `chk_accounts_signing_key_ref` `` | A check constraint on table `accounts` |
| `` A1 `chk_dev_import_technology` `` | A check constraint on table `devices` |
| `` A1 `chk_dev_serial_normal` `` | A check constraint on table `devices` |
| `` A1 `chk_dev_technology` `` | A check constraint on table `devices` |
| `` A1 `chk_entity_code_format` `` | A check constraint on table `entities` |
| `` A1 `chk_mf_serial_normal` `` | A check constraint on table `meter_fleet` |
| `` A1 `chk_reading_rate_bound` `` | A check constraint on table `meter_readings` |
| `` A1 `devices.enrollment_path` `` | Column `enrollment_path` of table `devices` |
| `` A1 `meter_readings.quality_status` `` | Column `quality_status` of table `meter_readings` |

## A2 — Hedera integration: the topics, the anchored messages, their hashes and the verification walks

| Identifier | What it names |
|---|---|
| `A2 §2` | Message envelope (every message, every topic) |
| `A2 §3.1` | Topic A — Meter data (the operator-signed head, both directions) |
| `A2 §3.4` | Topic D — Governance |
| `A2 §3.6` | Topic R — Regulatory (created at the Stage-1 key ceremony) |
| `A2 §4.2.1` | The aggregation worker — who calls `IssueGCBatch`, with which `(device, hour)` |
| `A2 §4.4` | StartupRecovery (crash safety — runs before serving traffic) |
| `A2 §11.3` | The canonical serialization — and the golden vector |

## A3 — Matching and cancellation statements

| Identifier | What it names |
|---|---|
| `A3 §3.1` | Preconditions (all enforced before any serial is selected) |
| `A3 §6.1` | Canonical JSON (source of truth) |

## A4 — API reference: every route, its request, its answers and its error codes

| Identifier | What it names |
|---|---|
| `A4 §1.1` | REST (browser and service clients) |
| `A4 §1.2` | REST + mTLS (meter ingest) |
| `A4 §1.6` | Pagination |
| `A4 §1.8` | Request bodies carry only the members their endpoint defines |
| `A4 §4.4` | `POST /v1/devices` |
| `A4 §4.5` | The remaining documented bodies |
| `A4 §5.1` | `POST /v1/meter-batches` — submit meter data |
| `A4 §5.2` | `GET /v1/meter-batches/{ingest_batch_id}` — anchor status |
| `A4 §5.3` | Ingest rules (enforced server-side) |
| `A4 §5.4` | `POST /v1/meter-batches/corrected` — submit a corrected re-read |
| `A4 §5.5` | The operator's gateway — what the client on the other side of the door does |
| `A4 §5.6` | `GET /v1/meter-devices` — the operator's device map |

## A6 — Security, key management and operations

| Identifier | What it names |
|---|---|
| `A6 §1` | Key inventory and custody |
| `A6 §1.2` | Platform service key — 2-of-2 co-signing (MAINNET PREREQUISITE) |
| `A6 §1.4` | Operator key custody — chosen at admission |
| `A6 §2` | Threat model |
| `A6 §2.3` | The open verifier's origin |
| `A6 §3` | Meter-signing reality (why the platform keys matter so much) |

## requirements — The requirements: the global rules, the state machines, the error taxonomy and the user stories

| Identifier | What it names |
|---|---|
| `requirements §2.4` | Ingest Submission & Meter Reading State Machines |

## Business rules

| Identifier | What it names |
|---|---|
| `BR-DEV-02` | A device's `physical_serial` must be unique among live registrations — `uq_dev_physical_serial` is scoped to `status <> 'DEREGISTERED'` |
| `BR-DEV-04` | Readings are validated per `(device, direction, interval)`, not against a single chronological high-water mark — so a weekly-pull or otherwise late batch is accepted out of order |
| `BR-DEV-05` | Gaps are not filled |
| `BR-DEV-06` | The operator's declaration is translated into Carboni's verdict before any computed check runs, and it is the only writer that reads `quality_flags` |
| `BR-GC-04` | Issuance is automatic; availability is regulator-gated |

## User stories

| Identifier | What it names |
|---|---|
| `US-03` | Installer Registers Device (scheme-enrolled, Measurement Body, GPS) (Role: Installer) |

## Architecture decision records

| Identifier | What it names |
|---|---|
| `ADR-003` | Configuration 1 is the scheme; other configurations out of scope |
| `ADR-009` | `record_hash` binds a frozen, archived pre-image, not a live row |
| `ADR-014` | Ingest carries interval values and cumulative register anchors |

## Decision-log entries

| Identifier | What it names |
|---|---|
| `E12` | Every deferred scheme scalar ships an implemented engineering default |
| `E44` | BR-DEV-06's checks run at ingest under the hour's policy version; a slot is the reading's own interval; the clear waits on #35 |
| `E49` | BR-DEV-06's change check reads an IMPORT reading's slot on Africa/Cairo civil time; EXPORT keeps UTC |
| `E201` | A deploy installs only a release-stamped binary and proves it by the running executable's digest; a rollback replaces the binary only, and the schema moves forward only |
| `E287` | A metering gateway connector, `cmd/gateway`, for the demo now and for production later |
| `E288` | The demo instance runs a live simulator through the gateway each hour; its readings and its operator's key are named stand-ins |
| `E293` | The gateway holds its expected network to the network the registry reports |
| `E296` | The change check judges against a rank over a lookback with a floor, a night check joins it, and the rule set anchors as a commitment plus one message per parameter family |
| `E303` | An operator's key custody is chosen at admission and frozen per key interval; a `CARBONI` operator's key is its own Vault Transit key, which its gateway and the console sign with; every operator-signed act is a step-up act; and a key is… |
| `E320` | `technology` is a closed domain; the night check and the change check judge a `SOLAR_PV` export only, and every other `EXPORT` technology meets the ceiling alone |
| `E349` | The reference connector takes a submission period — `hour`, `12h` or `day`, `day` by default, aligned to UTC — with a settle rule and an hourly split on refusal |
| `E350` | An operator's gateway maps its meters' serials to device codes before signing, from a device map read on the meter door's listener |
| `E353` | An operator's mTLS client certificate is issued from a request the operator generates: its private key never leaves the operator's host |
| `E365` | The reference connector ends a run as a fault on what time does not heal — a refused TLS handshake, its own certificate, a batch the registry no longer holds — and names on every run the refusals still waiting |
| `E366` | The reference connector splits a batch refused `READING_BEFORE_COMMISSIONING` hour by hour, as it does the other five interval-judged codes |
| `E368` | The open verifier and the metering connector are published as two public repositories under Apache-2.0, and the registry imports both, so each rule has one copy |

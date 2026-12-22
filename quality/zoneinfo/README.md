# Vendored Africa/Cairo zone data

BR-DEV-06(b) reads an `IMPORT` reading's slot on Africa/Cairo civil time (decision-log E49). The zone is
compiled into every binary from this directory and loaded with `time.LoadLocationFromTZData`, so the
clock a reading is judged on never depends on the host's zoneinfo, `ZONEINFO`, or the Go toolchain's
bundled copy. A clock change moved by Egypt reaches the registry only through a reviewed update here.

| File | What it is |
| --- | --- |
| `Africa_Cairo` | The TZif file for Africa/Cairo, compiled by `zic -b fat` from IANA tz release `2026d` |
| `version` | The IANA tz release id, `2026d`, logged at server and worker startup |
| `update.sh` | The rebuild recipe |

**Provenance of `2026d`.** `tzcode2026d.tar.gz` (sha256 `2f5c9f7f…d81791`) and `tzdata2026d.tar.gz` (sha256
`0cb2aa8e…cc7767`) from `https://data.iana.org/time-zones/releases/`, each with a good signature from the
tz coordinator's key `7E3792A9D8ACF7D633BC1588ED97E90E62AA7E34`. `zic` was built from that `tzcode`, and
compiling `africa` twice produced identical bytes: `Africa_Cairo` sha256
`2dfb7e1822d085a4899bd56a526b041681c84b55617daee91499fd1990a989fb`.

**To update** (a new release that changes Egypt, or routinely):

1. `bash quality/zoneinfo/update.sh <release>` — downloads the release, verifies both signatures,
   builds the release's own `zic`, and rewrites `Africa_Cairo` and `version`.
2. Update the release id and the three hashes above.
3. `go test ./quality/` — `TestTheVendoredCivilClockStatesEgyptsClockChanges` pins Egypt's 2026
   clock changes (spring-forward Friday 24 April 00:00 → 01:00, fall-back Thursday 29 October 24:00 →
   23:00). If Egypt has changed its rule, change the test to the new instants in the same commit, with the
   source of the change; a failing pin is never waved through.

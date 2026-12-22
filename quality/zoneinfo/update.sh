#!/usr/bin/env bash
# Rebuilds Africa_Cairo from a pinned IANA tz release. Usage: update.sh <release>, e.g. update.sh 2026d.
# See README.md in this directory for why the zone is vendored and what to check after an update.
set -euo pipefail

rel="${1:?usage: update.sh <IANA tz release, e.g. 2026d>}"
[[ "$rel" =~ ^[0-9]{4}[a-z]$ ]] || { echo "not a tz release id: $rel" >&2; exit 2; }
here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

base="https://data.iana.org/time-zones/releases"
for f in "tzcode$rel.tar.gz" "tzdata$rel.tar.gz"; do
  curl -sSf -o "$work/$f" "$base/$f"
  curl -sSf -o "$work/$f.asc" "$base/$f.asc"
  # The releases are signed by the tz coordinator (Paul Eggert, 7E3792A9D8ACF7D633BC1588ED97E90E62AA7E34).
  # The key must already be in the caller's keyring; an unverifiable signature stops the update.
  gpg --verify "$work/$f.asc" "$work/$f"
  shasum -a 256 "$work/$f"
done

mkdir "$work/tzdb"
tar -xzf "$work/tzcode$rel.tar.gz" -C "$work/tzdb"
tar -xzf "$work/tzdata$rel.tar.gz" -C "$work/tzdb"
# The release's own zic, so the compiled bytes depend on the release and not on the host's zic.
make -s -C "$work/tzdb" zic >/dev/null
# -b fat: every transition written out explicitly, not left to the footer rule.
"$work/tzdb/zic" -b fat -d "$work/out" "$work/tzdb/africa"

[[ "$(cat "$work/tzdb/version")" == "$rel" ]] || { echo "tarball states release $(cat "$work/tzdb/version"), not $rel" >&2; exit 1; }
cp "$work/out/Africa/Cairo" "$here/Africa_Cairo"
printf '%s\n' "$rel" > "$here/version"
shasum -a 256 "$here/Africa_Cairo"
echo "vendored Africa/Cairo from tz $rel; run: go test ./internal/measure/ -run CivilClock"

#!/bin/sh
# Collects the licence texts of the Rust crates linked into a binary of an Alpine package (docs/container.md): their
# licences (MIT, BSD and others) ask for them in binary copies.
# Usage: rust-crates.sh <dependency list> <Cargo.lock> <licence directory>
# The dependency list is the JSON that cargo-auditable wrote into the binary (its .dep-v0 section, inflated): the
# crates that were really linked. Each is downloaded from crates.io and verified against the Cargo.lock of the source the
# binary was built from. A crate without a licence text fails the run. CRATES_URL overrides where crates come from.
set -eu
deps=$1 lock=$2 out=$3
url=${CRATES_URL:-https://static.crates.io/crates}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# "local" crates are the source's own, with its licence files.
jq -r '.packages[] | select((.kind // "runtime") == "runtime" and .source != "local") | "\(.name) \(.version) \(.source)"' \
  "$deps" | sort >"$work/crates"
[ -s "$work/crates" ] || { echo "rust-crates: no crate in $deps" >&2; exit 1; }
# name, version and checksum of every package of the lock.
awk -F'"' '/^name = /{n=$2} /^version = /{v=$2} /^checksum = /{print n, v, $2}' "$lock" >"$work/sums"

while read -r name version source; do
  [ "$source" = crates.io ] || { echo "rust-crates: $name $version comes from $source, not crates.io" >&2; exit 1; }
  sum=$(awk -v n="$name" -v v="$version" '$1==n && $2==v {print $3}' "$work/sums")
  [ -n "$sum" ] || { echo "rust-crates: $name $version has no checksum in $lock" >&2; exit 1; }
  curl -fsSL --retry 3 -A wisp-image-build -o "$work/crate" "$url/$name/$name-$version.crate"
  echo "$sum  $work/crate" | sha256sum -c >/dev/null ||
    { echo "rust-crates: $name $version does not match the checksum of $lock" >&2; exit 1; }
  rm -rf "$work/x" && mkdir "$work/x"
  tar -xzf "$work/crate" -C "$work/x"
  found=
  for text in "$work/x/$name-$version"/*; do
    case ${text##*/} in
    COPYING* | COPYRIGHT* | LICENSE* | LICENCE* | NOTICE* | UNLICENSE*)
      [ -f "$text" ] && [ -s "$text" ] || continue
      mkdir -p "$out/$name-$version"
      cp "$text" "$out/$name-$version/"
      found=yes
      ;;
    esac
  done
  [ -n "$found" ] || { echo "rust-crates: $name $version has no licence text" >&2; exit 1; }
done <"$work/crates"
chmod -R a+rX "$out"
echo "rust-crates: the licence texts of $(wc -l <"$work/crates") crates"

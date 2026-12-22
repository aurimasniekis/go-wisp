#!/bin/sh
# Downloads the source of every Debian package in an image (docs/container.md).
# Usage: debian.sh <dpkg status file> <source directory> <skip list>
# Runs in the image's Debian base. A version the mirror no longer has comes from the snapshot the base was made from.
set -eu
status=$1 out=$2 skip=$3

mkdir -p /tmp/db "$out/debian"
cp "$status" /tmp/db/status
query() { dpkg-query --admindir=/tmp/db -W -f "$1"; }
{
  printf 'package\tversion\tsource package\tsource version\n'
  query '${db:Status-Status}\t${Package}\t${Version}\t${source:Package}\t${source:Version}\n' |
    sed -n 's/^installed\t//p' | sort
} >"$out/PACKAGES.tsv"
{
  tail -n +2 "$out/PACKAGES.tsv" | cut -f3,4 | tr '\t' '='
  # What a package was built from, beyond its own source: "name (= version), ...".
  query '${Built-Using}\n' | tr ',' '\n' | sed -n 's/^ *\([^ ]*\) (= \(.*\))$/\1=\2/p'
} | sort -u >/tmp/sources

list=/etc/apt/sources.list.d/debian.sources
stamp=$(sed -n 's|^# http://snapshot.debian.org/archive/debian/||p' "$list")
[ -n "$stamp" ] || { echo "$list names no snapshot" >&2; exit 1; }
sed 's/^Types: deb$/Types: deb-src/' "$list" >/tmp/current.sources
{
  cat /tmp/current.sources
  printf '\n'
  sed -e "s|^URIs: http://deb.debian.org/\(.*\)|URIs: http://snapshot.debian.org/archive/\1/$stamp\nCheck-Valid-Until: no|" \
    /tmp/current.sources
} >/tmp/all.sources
rm /etc/apt/sources.list.d/*
cp /tmp/all.sources /etc/apt/sources.list.d/sources.sources
apt-get update

cd "$out/debian"
printf 'source package\tversion\treason\n' >"$out/SKIPPED.tsv"
while IFS='=' read -r source version; do
  reason=$(awk -F'\t' -v s="$source" '$1=="debian" && $2==s {print $3}' "$skip")
  if [ -n "$reason" ]; then
    printf '%s\t%s\t%s\n' "$source" "$version" "$reason" >>"$out/SKIPPED.tsv"
    continue
  fi
  apt-get source --download-only --only-source "$source=$version"
  [ -f "${source}_${version#*:}.dsc" ] || { echo "no source for $source $version" >&2; exit 1; }
done </tmp/sources
chmod -R a+rX "$out"

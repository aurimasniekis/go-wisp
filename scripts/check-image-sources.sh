#!/bin/sh
# Fails unless each source image lists exactly the packages installed in the image it goes with (make image-sources).
# Usage: check-image-sources.sh <wisp image> <its source image> <brain image> <its source image>
set -eu
export LC_ALL=C
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# listed <source image> <file>: writes its PACKAGES.tsv, without the header, to the file. The image has no programs:
# the container is only created, to copy from.
listed() {
  id=$(docker create "$1" none)
  docker cp "$id:/PACKAGES.tsv" - >"$tmp/tar" || { docker rm "$id" >/dev/null; exit 1; }
  docker rm "$id" >/dev/null
  tar -xOf "$tmp/tar" >"$tmp/tsv"
  tail -n +2 "$tmp/tsv" | sort >"$2"
}

# compare <image> <source image> <status>: $tmp/image holds the packages of the image. A differing list exits with
# <status>, which publish-images.sh reads.
compare() {
  listed "$2" "$tmp/source"
  [ -s "$tmp/image" ] || { echo "no packages found in $1" >&2; exit 1; }
  diff -u "$tmp/image" "$tmp/source" || {
    echo "$2 does not list the packages of $1 (- is in the image, + in the source image): build both again" >&2
    exit "$3"
  }
  echo "$2 lists the $(wc -l <"$tmp/image") packages of $1"
}

# shellcheck disable=SC2016 # dpkg-query expands these
docker run --rm --network none --entrypoint dpkg-query "$1" \
  -W -f '${db:Status-Status}\t${Package}\t${Version}\t${source:Package}\t${source:Version}\n' >"$tmp/dpkg"
awk '$1=="installed" { sub(/^installed\t/, ""); print }' "$tmp/dpkg" | sort >"$tmp/image"
compare "$1" "$2" 3

# The columns docker/sources/alpine.sh writes, from apk's database.
docker run --rm --network none --entrypoint cat "$3" /lib/apk/db/installed >"$tmp/apk"
awk -F: '$1=="P"{p=$2} $1=="V"{v=$2} $1=="o"{o=$2} $1=="c"{c=$2} $1=="L"{l=$2}
  $0=="" && p!="" {print p "\t" v "\t" o "\t" c "\t" l; p=""}' "$tmp/apk" | sort >"$tmp/image"
compare "$3" "$4" 4

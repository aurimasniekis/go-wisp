#!/bin/sh
# Collects the source of the Alpine packages in an image, all but the skip list's, and the licence texts of every one
# of them (docs/container.md).
# Usage: alpine.sh <apk installed database> <source directory> <licence directory> <skip list>
# For each source package: its aports directory (APKBUILD and patches) at the commit the package was built from, and the
# upstream archives the APKBUILD names, verified against its sha512sums.
set -eu
db=$1 out=$2 licences=$3 skip=$4
mirror=https://distfiles.alpinelinux.org/distfiles/v$(cut -d. -f1,2 /etc/alpine-release)

mkdir -p "$out" "$licences/spdx"
awk -F: '$1=="P"{p=$2} $1=="V"{v=$2} $1=="o"{o=$2} $1=="c"{c=$2} $1=="L"{l=$2}
  $0=="" && p!="" {print p "\t" v "\t" o "\t" c "\t" l; p=""}' "$db" | sort >/tmp/packages
{
  printf 'package\tversion\tsource package\taports commit\tlicence\n'
  cat /tmp/packages
} >"$out/PACKAGES.tsv"
cp "$out/PACKAGES.tsv" "$licences/PACKAGES.tsv"

# aports lives on Alpine's GitLab, and GitHub mirrors it: a commit ID names the same files on both.
servers='https://gitlab.alpinelinux.org/alpine/aports.git https://github.com/alpinelinux/aports.git'
git init -q /tmp/aports
cd /tmp/aports
git remote add origin "${servers%% *}"
git config http.lowSpeedLimit 1000
git config http.lowSpeedTime 60

# from <command>: runs a git command against each server until one works, and asks that one first from then on.
from() {
  for url in $servers; do
    git remote set-url origin "$url"
    timeout 600 "$@" && { servers="$url $servers"; return 0; }
  done
  return 1
}

cut -f2,3,4 /tmp/packages | sort -u >/tmp/origins
# All commits in one fetch: repeated shallow fetches into one repository fail.
# shellcheck disable=SC2046 # one argument per commit
from git fetch -q --depth 1 --filter=blob:none origin $(cut -f3 /tmp/origins | sort -u) ||
  { echo "no server has the aports commits of the packages" >&2; exit 1; }
printf 'source package\tversion\treason\n' >"$out/SKIPPED.tsv"

while IFS="$(printf '\t')" read -r version origin commit; do
  path=$(git ls-tree -d --name-only "$commit" "main/$origin" "community/$origin")
  # The files are fetched here.
  if [ -z "$path" ] || ! from git checkout -q "$commit" -- "$path"; then
    echo "no aport for $origin at $commit" >&2
    exit 1
  fi
  dir=$out/$origin-$version
  cp -R "$path" "$dir"
  # shellcheck disable=SC1091,SC2154 # pkgver and pkgrel come from the APKBUILD
  built=$(set +u && cd "$dir" && . ./APKBUILD && echo "$pkgver-r$pkgrel")
  [ "$built" = "$version" ] || { echo "$origin: the aport is $built, the package $version" >&2; exit 1; }
  (cd "$dir" && SRCDEST="$dir/distfiles" DISTFILES_MIRROR="$mirror" abuild -F fetch verify)
  rm -rf "$dir/src"
  # The licence and copyright files at the top of each upstream archive.
  for archive in "$dir"/distfiles/*; do
    [ -f "$archive" ] || continue
    bsdtar -tf "$archive" >/tmp/list 2>/dev/null || continue
    grep -E '^(\./)?([^/]+/)?(COPYING|COPYRIGHT|LICEN[CS]E|NOTICE|UNLICENSE)[^/]*$' /tmp/list >/tmp/texts || continue
    rm -rf /tmp/extract && mkdir /tmp/extract
    bsdtar -xf "$archive" -C /tmp/extract -T /tmp/texts
    mkdir -p "$licences/$origin"
    find /tmp/extract -type f -exec cp {} "$licences/$origin/" \;
  done
  # A skipped package was still fetched, for its licence files.
  reason=$(awk -F'\t' -v s="$origin" '$1=="alpine" && $2==s {print $3}' "$skip")
  if [ -n "$reason" ]; then
    printf '%s\t%s\t%s\n' "$origin" "$version" "$reason" >>"$out/SKIPPED.tsv"
    rm -rf "$dir"
  fi
done </tmp/origins

# The standard text of every licence a package declares, for those whose source carries none.
for id in $(cut -f5 /tmp/packages | tr '() ' '\n\n\n' | grep -vxE 'AND|OR|WITH|' | sort -u); do
  cp "/usr/share/spdx/text/$id.txt" "$licences/spdx/"
done
cat >"$licences/README" <<'END'
Licences of the Alpine Linux packages in this image: PACKAGES.tsv lists them, <source package>/ holds the licence and
copyright files of its upstream source, and spdx/ the standard text of every licence they declare. ripgrep/crates/ holds
those of the Rust crates linked into ripgrep.

The source of these exact versions is published as an image next to this one, in the same registry repository, tagged
<version>-source, and kept as long as this image. It is built by docker/brain.Dockerfile (target brain-sources) of
https://github.com/aurimasniekis/go-wisp; its SKIPPED.tsv names the permissively licensed packages left out, and why.
END
chmod -R a+rX "$licences" "$out"

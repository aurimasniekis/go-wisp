#!/bin/sh
# Writes the licence texts of Go and of every module linked into the wisp binary, for any release platform and with or
# without -tags embedui, to <output dir>/go/: the release archives and the image ship them.
#   scripts/go-licences.sh <output dir>
# It takes each module's licence, copying and notice files, and those in the folders of its linked packages. It fails
# on a module without one.
set -eu

[ $# -eq 1 ] || { echo "usage: go-licences.sh <output dir>" >&2; exit 2; }
GO=${GO:-go}
# The platforms of .goreleaser.yml's build.
platforms="linux/amd64 linux/arm64 darwin/arm64"

mkdir -p "$1"
out=$(cd "$1" && pwd)/go
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# One "module@version, module dir, package dir" line per linked package. -e, because -tags embedui doesn't load
# completely before the UI is built (ui/dist); any other error fails below.
tab=$(printf '\t')
format="{{if .Error}}error$tab{{.Error}}{{else}}{{\$dir := .Dir}}{{with .Module}}{{if not .Main}}{{.Path}}@{{.Version}}$tab{{.Dir}}$tab{{\$dir}}{{end}}{{end}}{{end}}"
for platform in $platforms; do
  for tags in "" embedui; do
    CGO_ENABLED=0 GOOS=${platform%/*} GOARCH=${platform#*/} "$GO" list -e -tags "$tags" -deps -f "$format" ./cmd/wisp \
      >>"$tmp/list"
  done
done
if grep "^error$tab" "$tmp/list" | grep -v 'pattern all:dist: ' >&2; then
  echo "go-licences: go list failed" >&2
  exit 1
fi
grep -v "^error$tab" "$tmp/list" | sed '/^$/d' | LC_ALL=C sort -u >"$tmp/packages"
[ -s "$tmp/packages" ] || { echo "go-licences: no modules found" >&2; exit 1; }

# copy_licences <dir> <destination> copies the licence files directly in dir.
copy_licences() {
  for file in "$1"/*; do
    [ -f "$file" ] || continue
    case $(basename "$file" | tr '[:upper:]' '[:lower:]') in
      *.go) ;;
      licen[cs]e* | copying* | notice*)
        mkdir -p "$2"
        cp -f "$file" "$2/"
        chmod 0644 "$2/$(basename "$file")"
        ;;
    esac
  done
}

rm -rf "$out"
mkdir -p "$out"
cp "$("$GO" env GOROOT)/LICENSE" "$out/LICENSE"
chmod 0644 "$out/LICENSE"

while IFS=$tab read -r module root dir; do
  # The package's folder and its parents, up to the module's root.
  while :; do
    copy_licences "$dir" "$out/$module${dir#"$root"}"
    [ "$dir" != "$root" ] || break
    dir=$(dirname "$dir")
  done
done <"$tmp/packages"

modules=$(cut -f1 "$tmp/packages" | LC_ALL=C sort -u)
for module in $modules; do
  # The module's own folder must hold one: a licence of a single package doesn't cover the rest.
  [ -n "$(find "$out/$module" -maxdepth 1 -type f 2>/dev/null)" ] ||
    { echo "go-licences: no licence file in $module" >&2; exit 1; }
done
echo "$out: Go and $(echo "$modules" | wc -l | tr -d ' ') modules"

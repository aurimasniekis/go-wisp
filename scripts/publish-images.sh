#!/usr/bin/env bash
# Builds and publishes the images of a version tag: wisp's and the brain's, both without Claude Code, and their source
# images (docs/container.md, "Published images"). The release workflow runs it; the images workflow runs both steps against a registry on its runner.
#
# Usage: publish-images.sh build|push <version tag, such as v0.1.0>
#
#   build  builds the four images into the local Docker store, checks that each source image lists the packages of its
#          image and that no image holds Claude Code (scripts/check-no-claude.py). BUILD_FLAGS goes to every docker build.
#   push   pushes what build left, sources first. It needs a Docker login, and reads the version tags from the git
#          remote to decide whether X.Y and latest move. Safe to run again: it never replaces a version or source tag.
#          Run one push at a time.
#
# WISP_REPO and BRAIN_REPO name the two repositories, WISP_TAGS_REMOTE the git remote (origin) with the version tags.
set -euo pipefail
export LC_ALL=C

wisp_repo=${WISP_REPO:-docker.io/aurimasniekis/wisp}
brain_repo=${BRAIN_REPO:-docker.io/aurimasniekis/wisp-brain}

die() { echo "publish-images: $*" >&2; exit 1; }

[ $# -eq 2 ] || die "usage: publish-images.sh build|push <version tag>"
mode=$1 tag=$2
n='(0|[1-9][0-9]*)'
[[ $tag =~ ^v$n\.$n\.$n(-[0-9A-Za-z.-]+)?$ ]] || die "$tag is not a version tag such as v0.1.0 or v0.1.0-rc.1"
version=${tag#v}
[[ $version != *-source && ${#version} -le 120 ]] || die "$version cannot be an image tag here"

# no_claude <image>: fails when a layer of the image holds Claude Code, which must never be published.
no_claude() {
  docker save "$1" | python3 -I scripts/check-no-claude.py "$1" || die "$1 did not pass the Claude Code check"
}

check_sources() {
  scripts/check-image-sources.sh "$wisp_repo:$version" "$wisp_repo:$version-source" \
    "$brain_repo:$version" "$brain_repo:$version-source"
}

build() {
  make image IMAGE_TARGET=wisp-base IMAGE="$wisp_repo:$version" VERSION="$version"
  make brain-image BRAIN_IMAGE_TARGET=brain-base BRAIN_IMAGE="$brain_repo:$version" VERSION="$version"
  # Also runs check-image-sources.sh.
  make image-sources IMAGE="$wisp_repo:$version" BRAIN_IMAGE="$brain_repo:$version" VERSION="$version"
  local ref
  for ref in "$wisp_repo:$version" "$wisp_repo:$version-source" "$brain_repo:$version" "$brain_repo:$version-source"; do
    no_claude "$ref"
  done
}

# published <ref>: prints the digest of a tag in the registry, or nothing when there is no such tag. Any other failure
# stops the script: a registry that does not answer must not read as "not published".
published() {
  local out
  if out=$(docker buildx imagetools inspect "$1" --format '{{.Manifest.Digest}}' 2>&1); then
    [[ $out =~ ^sha256:[0-9a-f]{64}$ ]] || die "no digest for $1: $out"
    echo "$out"
  elif [[ $out != *"$1: not found"* ]]; then
    die "cannot look up $1: $out"
  fi
}

# highest <prefix>: the highest release (no prerelease) that starts with it among the version tags in $tags.
highest() {
  { grep -E "^v$n\.$n\.$n$" || true; } <<<"$tags" | { grep "^v$1" || true; } | sort -V | tail -n 1
}

push() {
  local repo image source
  local -A have_image have_source pulled

  # What an earlier run of this version left in the registry.
  for repo in "$wisp_repo" "$brain_repo"; do
    image=$(published "$repo:$version")
    source=$(published "$repo:$version-source")
    [[ -z $image || -n $source ]] || die "$repo:$version is published without $repo:$version-source"
    have_image[$repo]=$image have_source[$repo]=$source
    # A published source tag stays as it is, so the image pushed now must match it, not the one just built.
    if [[ -z $image && -n $source ]]; then
      docker pull "$repo:$version-source"
      pulled[$repo]=yes
    fi
  done
  # check-image-sources.sh exits 3 when wisp's lists differ and 4 when the brain's do.
  local status=0 differs=
  check_sources || status=$?
  case $status in
    0) ;;
    3) differs=$wisp_repo ;;
    4) differs=$brain_repo ;;
  esac
  if [[ -n $differs && -n ${pulled[$differs]:-} ]]; then
    die "the published $differs:$version-source does not list the packages of this build, and source tags are never replaced: release a new version"
  fi
  [[ $status == 0 ]] || die "the source images do not pass the check against their images (above)"

  # Every source before any image, so no image is ever offered without its source.
  for repo in "$wisp_repo" "$brain_repo"; do
    [[ -n ${have_source[$repo]} ]] || docker push "$repo:$version-source"
  done
  for repo in "$wisp_repo" "$brain_repo"; do
    if [[ -n ${have_image[$repo]} ]]; then
      echo "$repo:$version is already published: left as it is"
    else
      docker push "$repo:$version"
    fi
  done

  # X.Y and latest point at releases only, and never go back: a prerelease moves neither, and neither does a rerun or
  # a patch of an older line once a higher version is tagged.
  # The tags are read from the remote now, not from the checkout, so one pushed while this ran counts. The repository is
  # public, so this needs no credential.
  local minor=${version%.*} aliases=() alias digest tags
  if [[ $version != *-* ]]; then
    tags=$(git ls-remote --tags --refs "${WISP_TAGS_REMOTE:-origin}" 'v*') || die "cannot read the version tags"
    tags=$(sed 's|^.*refs/tags/||' <<<"$tags")
    [[ $(highest "${minor//./\\.}\\.") != "$tag" ]] || aliases+=("$minor")
    [[ $(highest "") != "$tag" ]] || aliases+=(latest)
  fi

  local summary=${GITHUB_STEP_SUMMARY:-/dev/stdout}
  printf '### Images of %s\n\n| Image | Digest |\n|---|---|\n' "$version" >>"$summary"
  # shellcheck disable=SC2016 # the backticks are Markdown
  for repo in "$wisp_repo" "$brain_repo"; do
    digest=$(published "$repo:$version")
    [[ -n $digest ]] || die "$repo:$version is missing after the push"
    for alias in "${aliases[@]}"; do
      # A tag for the same index: the digest does not change.
      docker buildx imagetools create -t "$repo:$alias" "$repo@$digest"
      [[ $(published "$repo:$alias") == "$digest" ]] || die "$repo:$alias does not have the digest of $repo:$version"
    done
    printf '| `%s:%s` | `%s` |\n' "$repo" "$version" "$digest" >>"$summary"
    source=$(published "$repo:$version-source")
    printf '| `%s:%s-source` | `%s` |\n' "$repo" "$version" "$source" >>"$summary"
  done
  printf '\nAlso tagged: %s\n' "${aliases[*]:-nothing}" >>"$summary"
}

case $mode in
  build) build ;;
  push) push ;;
  *) die "usage: publish-images.sh build|push <version tag>" ;;
esac

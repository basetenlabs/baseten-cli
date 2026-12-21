#!/usr/bin/env bash
# CI only: run by .github/workflows/publish.yml, not by people (see README.md).
#
# Anyone with write access can edit a draft release, so this checks the draft
# again, replaces whatever is attached to it with the checked archives, and
# publishes it. Then it checks the published assets' digests: with immutable
# releases on, they can't change after that, and the tap is only updated if
# they match. Run from the directory holding the archives.
#
# Env: GH_TOKEN, TAG, KIND, RELEASE_ID
set -euo pipefail
# shellcheck source=.github/scripts/lib.sh
source "$(dirname "$0")/lib.sh"

api="repos/$GITHUB_REPOSITORY/releases/$RELEASE_ID"
# Work the release type out from the tag again rather than trusting
# the check job's outputs alone.
if [[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-rc\.[0-9]+$ && "$KIND" == rc ]]; then
  prerelease=true
  latest=false
  title="[UNSTABLE] $TAG"
elif [[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && "$KIND" == stable ]]; then
  prerelease=false
  latest=true
  title="$TAG"
else
  fail "$TAG and the release type $KIND don't match"
fi

release=$(gh api "$api")
name=$(jq -r .name <<<"$release")
title_ok=false
if [[ "$name" != *[[:cntrl:]]* ]]; then
  if [[ "$KIND" == rc && "$name" == "$title"* ]] || [[ "$name" == "$title" ]]; then
    title_ok=true
  fi
fi
if [[ "$title_ok" != true ]] || ! jq -e --arg tag "$TAG" --argjson pre "$prerelease" \
  '.draft == true and .tag_name == $tag and .prerelease == $pre' <<<"$release" >/dev/null; then
  fail "The draft release for $TAG changed after it was checked"
fi

for id in $(jq -r '.assets[].id' <<<"$release"); do
  gh api -X DELETE "repos/$GITHUB_REPOSITORY/releases/assets/$id"
done
files=(*.tar.gz *.zip checksums.txt)
for f in "${files[@]}"; do
  gh api -X POST "https://uploads.github.com/$api/assets?name=$f" \
    -H "Content-Type: application/octet-stream" --input "$f" --jq .name
done

expected=$(for f in "${files[@]}"; do echo "$f sha256:$(sha256sum "$f" | cut -d' ' -f1)"; done | sort)
check_assets() {
  [[ "$(gh api "$api" --jq '.assets[] | "\(.name) \(.digest)"' | sort)" == "$expected" ]] ||
    fail "the assets on the $1 release don't match the checked archives"
}
check_assets draft

published=$(gh api -X PATCH "$api" -F draft=false -F prerelease="$prerelease" -f make_latest="$latest")
# If anything was swapped between the last check and publishing,
# delete the release rather than leave it up: with immutable releases
# it can't be fixed in place, and the tap isn't updated.
if ! jq -e --arg tag "$TAG" '.draft == false and .tag_name == $tag' <<<"$published" >/dev/null ||
   ! ( check_assets published ); then
  gh api -X DELETE "$api" || true
  fail "$TAG didn't publish as checked, so its release was deleted. Investigate who changed it, then release a new version."
fi
jq -r .html_url <<<"$published"
if [[ "$(gh api "$api" --jq .immutable)" != true ]]; then
  echo "::warning::$TAG is published but not immutable. Turn on immutable releases for this repository."
fi

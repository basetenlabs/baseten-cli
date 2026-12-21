#!/usr/bin/env bash
# CI only: run by .github/workflows/publish.yml, not by people (see README.md).
#
# Anyone with write access can edit a draft release, so this checks the draft
# again, replaces whatever is attached to it with the checked archives, and
# publishes it. Then it checks the published assets' digests: with immutable
# releases on, they can't change after that, and the tap is only updated if
# they match. Run from the directory holding the archives.
#
#
# If the job is re-run after the release was published (say the tap push
# failed), it carries on only if the published release is exactly what this
# script would have published.
#
# Env: GH_TOKEN, TAG, KIND, RELEASE_ID, HEAD_SHA (the commit release.yml built)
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

# Upload only the archives that checksums.txt lists, which check-archives.sh
# verified, plus checksums.txt itself. The build artifact comes from code at
# the tag, so anything else in this directory is ignored.
mapfile -t files < <(awk '{print $2}' checksums.txt)
files+=(checksums.txt)
expected=$(for f in "${files[@]}"; do echo "$f sha256:$(sha256sum "$f" | cut -d' ' -f1)"; done | sort)
assets_match() {
  [[ "$(gh api "$api" --jq '.assets[] | "\(.name) \(.digest)"' | sort)" == "$expected" ]]
}
# The tag can still be moved until the release is published.
tag_unmoved() {
  [[ "$(tag_commit "$TAG")" == "$HEAD_SHA" ]]
}

release=$(gh api "$api")
title_ok=false
if title_is_clean <<<"$release"; then
  name=$(jq -r .name <<<"$release")
  if [[ "$KIND" == rc && "$name" == "$title"* ]] || [[ "$name" == "$title" ]]; then
    title_ok=true
  fi
fi
same_release() {
  [[ "$title_ok" == true ]] && jq -e --arg tag "$TAG" --argjson pre "$prerelease" \
    '.tag_name == $tag and .prerelease == $pre' <<<"$release" >/dev/null
}

if [[ "$(jq -r .draft <<<"$release")" == false ]]; then
  if same_release && assets_match && tag_unmoved; then
    echo "$TAG is already published with the checked archives, so this is a re-run. Carrying on."
    exit 0
  fi
  fail "The release for $TAG was published, but not as checked. Investigate who changed it."
fi
same_release || fail "The draft release for $TAG changed after it was checked"
tag_unmoved || fail "Tag $TAG no longer points at $HEAD_SHA, the commit release.yml built. Investigate who moved it."

for id in $(jq -r '.assets[].id' <<<"$release"); do
  gh api -X DELETE "repos/$GITHUB_REPOSITORY/releases/assets/$id"
done
for f in "${files[@]}"; do
  gh api -X POST "https://uploads.github.com/$api/assets?name=$f" \
    -H "Content-Type: application/octet-stream" --input "$f" --jq .name
done

assets_match || fail "the assets on the draft release don't match the checked archives"

published=$(gh api -X PATCH "$api" -F draft=false -F prerelease="$prerelease" -f make_latest="$latest")
# If anything was swapped or the tag moved between the last check and
# publishing, delete the release rather than leave it up: with immutable
# releases it can't be fixed in place, and the tap isn't updated.
if ! jq -e --arg tag "$TAG" '.draft == false and .tag_name == $tag' <<<"$published" >/dev/null ||
   ! assets_match || ! tag_unmoved; then
  if gh api -X DELETE "$api"; then
    fail "$TAG didn't publish as checked, so its release was deleted. Investigate who changed it, then release a new version."
  fi
  fail "$TAG didn't publish as checked, and deleting it failed. Delete it by hand now at $(jq -r .html_url <<<"$published"), investigate who changed it, then release a new version."
fi
jq -r .html_url <<<"$published"
if [[ "$(gh api "$api" --jq .immutable)" != true ]]; then
  echo "::warning::$TAG is published but not immutable. Turn on immutable releases for this repository."
fi

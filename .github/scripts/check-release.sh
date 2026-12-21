#!/usr/bin/env bash
# CI only: run by .github/workflows/publish.yml, not by people (see README.md).
#
# Checks every claim the workflow_run event makes against the repository:
# any workflow named "release" can trigger publish.yml, including one pushed to
# a branch named like a tag. Writes tag, version, kind and release-id to
# $GITHUB_OUTPUT.
#
# Env: GH_TOKEN, TAG, HEAD_SHA, EVENT, WORKFLOW_PATH, HEAD_REPO
set -euo pipefail
# shellcheck source=.github/scripts/lib.sh
source "$(dirname "$0")/lib.sh"

[[ "$EVENT" == push && "$WORKFLOW_PATH" == .github/workflows/release.yml && "$HEAD_REPO" == "$GITHUB_REPOSITORY" ]] ||
  fail "the triggering run is not release.yml run by a push to this repository"

if [[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-rc\.[0-9]+$ ]]; then
  kind=rc
elif [[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  kind=stable
else
  fail "$TAG is not a vX.Y.Z or vX.Y.Z-rc.N tag"
fi

# The tag must point at the commit release.yml built.
ref=$(gh api "repos/$GITHUB_REPOSITORY/git/ref/tags/$TAG") || fail "there is no tag $TAG"
sha=$(jq -r .object.sha <<<"$ref")
if [[ "$(jq -r .object.type <<<"$ref")" == tag ]]; then
  sha=$(gh api "repos/$GITHUB_REPOSITORY/git/tags/$sha" --jq .object.sha)
fi
[[ "$sha" == "$HEAD_SHA" ]] || fail "tag $TAG points at $sha, but release.yml built $HEAD_SHA"

# The release must still be a draft: this workflow uploads the
# archives and then publishes it, and with immutable releases nothing
# can be added after that. Its pre-release checkbox and title must
# agree with the tag, so an RC never becomes "Latest" or updates the
# stable formula.
# shellcheck disable=SC2016 # $ENV.TAG is jq, not shell
releases=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases" \
  --jq '.[] | select(.tag_name == $ENV.TAG) | {id, draft, prerelease, name}' | jq -s .)
count=$(jq length <<<"$releases")
[[ "$count" == 1 ]] ||
  fail "Found $count releases for $TAG instead of one. Create one draft release for the tag, then push the tag (see CONTRIBUTING.md)."
release=$(jq '.[0]' <<<"$releases")
[[ "$(jq -r .draft <<<"$release")" == true ]] ||
  fail "The release for $TAG is already published. Save it as a draft before pushing the tag, and let this workflow publish it (see CONTRIBUTING.md)."
is_prerelease=$(jq -r .prerelease <<<"$release")
name=$(jq -r .name <<<"$release")
[[ "$name" != *[[:cntrl:]]* ]] || fail "The title of the release for $TAG contains control characters"
if [[ "$kind" == rc ]]; then
  [[ "$is_prerelease" == true && "$name" == "[UNSTABLE] $TAG"* ]] ||
    fail "$TAG is a prerelease tag, so the release must be marked as a pre-release with a title starting with \"[UNSTABLE] $TAG\"."
else
  [[ "$is_prerelease" == false && "$name" == "$TAG" ]] ||
    fail "$TAG is a stable tag, so the release must not be marked as a pre-release and must be titled \"$TAG\"."
  status=$(gh api "repos/$GITHUB_REPOSITORY/compare/$HEAD_SHA...main" --jq .status)
  [[ "$status" == ahead || "$status" == identical ]] || fail "stable tag $TAG points at $HEAD_SHA, which is not on main"
fi

{
  echo "tag=$TAG"
  echo "version=${TAG#v}"
  echo "kind=$kind"
  echo "release-id=$(jq -r .id <<<"$release")"
} >> "$GITHUB_OUTPUT"

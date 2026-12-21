# shellcheck shell=bash
# Sourced by the other scripts in this directory. See README.md: these run
# only in GitHub Actions, from main.
if [[ "${GITHUB_ACTIONS:-}" != true ]]; then
  echo "${0##*/} runs only in GitHub Actions (see .github/scripts/README.md). To start a release, use scripts/release.sh." >&2
  exit 1
fi

fail() {
  echo "::error::$*"
  exit 1
}

# Prints the commit tag $1 points at, following an annotated tag.
tag_commit() {
  local ref sha
  ref=$(gh api "repos/$GITHUB_REPOSITORY/git/ref/tags/$1") || return 1
  sha=$(jq -r .object.sha <<<"$ref")
  if [[ "$(jq -r .object.type <<<"$ref")" == tag ]]; then
    sha=$(gh api "repos/$GITHUB_REPOSITORY/git/tags/$sha" --jq .object.sha)
  fi
  echo "$sha"
}

# Succeeds if the release JSON on stdin has a title with no control
# characters. Checked in jq, because $(...) drops trailing newlines.
title_is_clean() {
  jq -e '.name | type == "string" and (explode | all(. >= 32 and (. < 127 or . > 159)))' >/dev/null
}

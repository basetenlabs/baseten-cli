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

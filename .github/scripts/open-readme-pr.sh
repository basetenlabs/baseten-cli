#!/usr/bin/env bash
# CI only: run by .github/workflows/publish.yml, not by people (see README.md).
#
# Opens the pull request that points the README's install links at a new
# stable release. Run from a checkout of main.
#
# Env: GH_TOKEN, TAG, VERSION, RELEASER
set -euo pipefail
# shellcheck source=.github/scripts/lib.sh
source "$(dirname "$0")/lib.sh"

git config user.name "github-actions[bot]"
git config user.email "41898282+github-actions[bot]@users.noreply.github.com"
git checkout --quiet -B "readme-$TAG"
sed -i "s|releases/download/v[0-9][0-9.]*/baseten_[0-9][0-9.]*_|releases/download/$TAG/baseten_${VERSION}_|g" README.md
if git diff --quiet README.md; then
  echo "README already references $TAG"
  exit 0
fi
git add README.md
git commit -m "Point the README install links at $TAG"
# Force, so a re-run replaces the branch a failed run left behind.
git push --force origin "HEAD:readme-$TAG"
if [[ "$(gh pr list --head "readme-$TAG" --state open --json number --jq length)" != 0 ]]; then
  echo "The README pull request for $TAG is already open"
  exit 0
fi
gh pr create --title "Point the README install links at $TAG" \
  --body "Automated follow-up to the $TAG release: the release-verification CI check fails on every PR until the README references the newest release." \
  --reviewer "$RELEASER"

#!/usr/bin/env bash
# Starts a release: saves the draft GitHub release, then tags the commit and
# pushes the tag. The tag runs the release workflow; after approval, the
# publish workflow attaches the binaries and publishes the draft. See
# "Releasing" in CONTRIBUTING.md.
#
# Usage:
#   scripts/release.sh vX.Y.Z --notes-file highlights.md [--commit REF] [--dry-run] [--yes]
#   scripts/release.sh vX.Y.Z-rc.N --notes "For <team>: <purpose>" [--commit REF] [--dry-run] [--yes]
#
# Stable releases tag origin/main by default (--commit must be on main). The
# notes file holds everything above "## What's Changed"; the script appends
# GitHub's generated notes without the New Contributors section.
#
# Release candidates tag HEAD by default (--commit can name any commit pushed
# to a branch), are marked as pre-releases, and are titled
# "[UNSTABLE] vX.Y.Z-rc.N".
#
# --dry-run checks everything and shows the release without creating it.
# --yes skips the confirmation prompt.
set -euo pipefail

repo=basetenlabs/baseten-cli

die() {
  echo "release.sh: $*" >&2
  exit 1
}

usage() {
  sed -n '7,9p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

version="" notes="" notes_file="" commit="" dry_run=false yes=false
while (($#)); do
  case "$1" in
    --notes) [[ $# -ge 2 ]] || usage; notes="$2"; shift 2 ;;
    --notes-file) [[ $# -ge 2 ]] || usage; notes_file="$2"; shift 2 ;;
    --commit) [[ $# -ge 2 ]] || usage; commit="$2"; shift 2 ;;
    --dry-run) dry_run=true; shift ;;
    --yes) yes=true; shift ;;
    -h | --help) usage ;;
    -*) die "unknown option $1" ;;
    *) [[ -z "$version" ]] || usage; version="$1"; shift ;;
  esac
done
[[ -n "$version" ]] || usage

if [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-rc\.[0-9]+$ ]]; then
  kind=rc
elif [[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  kind=stable
else
  die "$version is not a vX.Y.Z or vX.Y.Z-rc.N version"
fi

command -v gh >/dev/null || die "needs the GitHub CLI (gh)"
gh auth status >/dev/null 2>&1 || die "gh is not logged in (run gh auth login)"
[[ "$(git remote get-url origin)" =~ github\.com[:/]$repo(\.git)?$ ]] ||
  die "origin is not $repo"

echo "Fetching origin..."
git fetch --quiet origin

git ls-remote --exit-code --tags origin "refs/tags/$version" >/dev/null &&
  die "tag $version already exists on origin"
git rev-parse --quiet --verify "refs/tags/$version" >/dev/null &&
  die "tag $version already exists locally (git tag -d $version if it's a leftover)"
# Lists drafts too, since you have write access.
count=$(gh api --paginate "repos/$repo/releases" --jq ".[] | select(.tag_name == \"$version\") | .id" | wc -l)
[[ "$count" -eq 0 ]] ||
  die "a release for $version already exists; delete it first if it's a leftover draft"

if [[ "$kind" == stable ]]; then
  sha=$(git rev-parse --verify "${commit:-origin/main}^{commit}") || die "can't resolve ${commit:-origin/main}"
  git merge-base --is-ancestor "$sha" origin/main || die "$sha is not on main; stable releases must be"
  [[ -z "$notes" ]] || die "stable releases take --notes-file, not --notes"
  [[ -n "$notes_file" ]] || die "stable releases need --notes-file with the highlights (see CONTRIBUTING.md)"
  [[ -s "$notes_file" ]] || die "$notes_file is missing or empty"
  title="$version"
  prerelease=false
  echo "Generating release notes..."
  generated=$(gh api "repos/$repo/releases/generate-notes" -f tag_name="$version" -f target_commitish="$sha" --jq .body)
  # Drop the New Contributors section, up to the next section or the Full Changelog line.
  generated=$(awk '/^## New Contributors/ {skip=1; next}
    skip && (/^## / || /^\*\*Full Changelog\*\*/) {skip=0}
    !skip' <<<"$generated")
  body="$(cat "$notes_file")"$'\n\n'"$generated"
else
  sha=$(git rev-parse --verify "${commit:-HEAD}^{commit}") || die "can't resolve ${commit:-HEAD}"
  [[ -n "$(git branch -r --contains "$sha")" ]] ||
    die "$sha isn't on any pushed branch; push it first"
  if [[ -n "$notes_file" ]]; then
    body=$(cat "$notes_file")
  else
    body="$notes"
  fi
  [[ -n "${body//[[:space:]]/}" ]] ||
    die "release candidates need --notes saying which team needs it and why"
  title="[UNSTABLE] $version"
  prerelease=true
fi

# shellcheck disable=SC2001 # indents every line, which ${body//} can't do
indented_body=$(sed 's/^/  | /' <<<"$body")
cat <<EOF

Release:  $version ($kind)
Title:    $title
Commit:   $sha
          $(git log -1 --format='%s (%an, %ad)' --date=short "$sha")
Notes:
$indented_body

This saves a draft release, then pushes tag $version to origin, which starts
the build. Publishing waits for approval from a release approver.
EOF

if $dry_run; then
  echo
  echo "Dry run: nothing was created."
  exit 0
fi
if ! $yes; then
  read -r -p "Continue? [y/N] " answer
  [[ "$answer" == [yY] ]] || die "cancelled"
fi

notes_tmp=$(mktemp)
trap 'rm -f "$notes_tmp"' EXIT
printf '%s\n' "$body" >"$notes_tmp"

gh release create "$version" --repo "$repo" --draft --prerelease="$prerelease" \
  --title "$title" --target "$sha" --notes-file "$notes_tmp" >/dev/null
echo "Saved the draft release."

if ! { git tag "$version" "$sha" && git push origin "refs/tags/$version"; }; then
  echo "Pushing the tag failed, so the draft is being deleted." >&2
  gh release delete "$version" --repo "$repo" --yes >/dev/null || true
  git tag -d "$version" >/dev/null 2>&1 || true
  die "couldn't push tag $version (only release approvers can push stable tags)"
fi
echo "Pushed tag $version."

run_url=""
for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
  run_url=$(gh run list --repo "$repo" --workflow release.yml --branch "$version" --limit 1 --json url --jq '.[0].url // ""')
  [[ -n "$run_url" ]] && break
  sleep 5
done

cat <<EOF

Build: ${run_url:-https://github.com/$repo/actions/workflows/release.yml}

When the build finishes, the publish workflow waits for approval. Send its run
link to a release approver other than yourself:
  gh run list --repo $repo --workflow publish.yml --limit 3
Don't publish the draft yourself.
EOF

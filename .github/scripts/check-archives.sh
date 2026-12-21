#!/usr/bin/env bash
# CI only: run by .github/workflows/publish.yml, not by people (see README.md).
#
# Checks that checksums.txt lists exactly the six archives for $VERSION and
# that they match it. Run from the directory holding the archives.
#
# Env: VERSION
set -euo pipefail
# shellcheck source=.github/scripts/lib.sh
source "$(dirname "$0")/lib.sh"

expected=$(
  for os in darwin linux; do for arch in amd64 arm64; do echo "baseten_${VERSION}_${os}_${arch}.tar.gz"; done; done
  for arch in amd64 arm64; do echo "baseten_${VERSION}_windows_${arch}.zip"; done
)
if [[ "$(awk '{print $2}' checksums.txt | sort)" != "$(sort <<<"$expected")" ]]; then
  echo "::error::checksums.txt doesn't list exactly the six archives for $VERSION"
  exit 1
fi
sha256sum --check --strict checksums.txt

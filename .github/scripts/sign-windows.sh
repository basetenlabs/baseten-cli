#!/usr/bin/env bash
# CI only: run by GoReleaser in .github/workflows/release.yml, not by people
# (see README.md). Unlike the other scripts here, it doesn't refuse to run
# elsewhere, because GoReleaser calls it on local builds too, where it does
# nothing.
#
# Signs a Windows binary with Azure Artifact Signing. GoReleaser runs this
# after every build (see builds.hooks.post in .goreleaser.yaml) and it does
# nothing for other operating systems.
#
# The release workflow sets WINDOWS_SIGNING=required, fetches an Artifact
# Signing token, and downloads jsign. Elsewhere (local builds, snapshots)
# Windows binaries are left unsigned.
#
# Usage: sign-windows.sh <goos> <path-to-binary>
set -euo pipefail

goos="$1"
binary="$2"

if [[ "$goos" != windows ]]; then
  exit 0
fi

if [[ "${WINDOWS_SIGNING:-}" != required ]]; then
  echo "WINDOWS_SIGNING is not \"required\", so $binary is left unsigned"
  exit 0
fi

: "${JSIGN_JAR:?JSIGN_JAR must point to the jsign jar}"
: "${ARTIFACT_SIGNING_ENDPOINT:?}"
: "${ARTIFACT_SIGNING_ACCOUNT:?}"
: "${ARTIFACT_SIGNING_PROFILE:?}"
# Access token for https://codesigning.azure.net, fetched by the release
# workflow right after Azure login. jsign reads it from the environment so it
# never appears on a command line.
: "${ARTIFACT_SIGNING_TOKEN:?ARTIFACT_SIGNING_TOKEN must hold an Artifact Signing access token}"

# The certificates are valid for three days, so the RFC 3161 timestamp is
# what keeps the signature valid after that.
java -jar "$JSIGN_JAR" \
  --storetype TRUSTEDSIGNING \
  --keystore "$ARTIFACT_SIGNING_ENDPOINT" \
  --storepass env:ARTIFACT_SIGNING_TOKEN \
  --alias "$ARTIFACT_SIGNING_ACCOUNT/$ARTIFACT_SIGNING_PROFILE" \
  --alg SHA-256 \
  --tsaurl http://timestamp.acs.microsoft.com \
  --tsmode RFC3161 \
  --name "Baseten CLI" \
  --url https://github.com/basetenlabs/baseten-cli \
  "$binary"

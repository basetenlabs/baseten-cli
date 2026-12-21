# CI scripts

These scripts are steps of the [release](../workflows/release.yml) and [publish](../workflows/publish.yml) workflows. They're kept out of the YAML so they're easier to read, lint and review. Only GitHub Actions runs them: each one refuses to run unless `GITHUB_ACTIONS` is `true`, except `sign-windows.sh`, which GoReleaser also calls on local builds, where it leaves binaries unsigned. To start a release, use [`scripts/release.sh`](../../scripts/release.sh) (see "Releasing" in [CONTRIBUTING.md](../../CONTRIBUTING.md)).

| Script | Job | What it does |
| --- | --- | --- |
| `sign-windows.sh` | release.yml build (GoReleaser hook) | Signs each Windows binary with Azure Artifact Signing |
| `check-release.sh` | check | Checks the tag, the draft release and the build run that triggered the workflow |
| `verify-windows-signatures.ps1` | verify-windows-signature | Checks each `baseten.exe` is signed by Baseten Labs, Inc. and timestamped |
| `check-archives.sh` | publish | Checks `checksums.txt` lists exactly the six archives, and that they match it |
| `publish-release.sh` | publish | Checks the draft again, attaches the archives, publishes the release and checks the published digests |
| `update-homebrew-tap.sh` | publish | Writes the formulas from the checked checksums and pushes them to the tap |
| `open-readme-pr.sh` | publish | Opens the README pull request for a stable release |

## Where they run from

`sign-windows.sh` runs from the tagged commit, like the rest of the build. The publish workflow's scripts don't.

The publish job holds the Homebrew tap app's key, so it may only run reviewed code. GitHub runs `workflow_run` workflows from main's copy of the workflow file, and `publish.yml` checks these scripts out at that same commit (`github.sha`), never at the release tag. Anyone with write access can push an RC tag, so code from a tag must never run in that workflow: don't check out the tag, or run anything from the build's artifact.

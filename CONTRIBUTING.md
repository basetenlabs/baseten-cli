# Contributing

## Contribution policy

We only accept contributions from users of the Baseten CLI (in practice, Baseten users) whose changes come from their own use of the project. Given the cost of review and maintenance, we don't accept unsolicited contributions from non-users, such as changes found by scanning the codebase with AI or other tools. We may ask how you use the Baseten CLI and close pull requests that don't meet this policy.

Report security issues through our [vulnerability disclosure policy](https://www.baseten.co/security/vdp/), not GitHub issues or pull requests.

## Authoring commands

- Files: `command.<name>.go` where `<name>` is the top-level subcommand (`command.api.go` covers all `api` subcommands); split only when a group grows large.
- Public (`cmd/`): a `Command` struct plus a flags struct embedding `CommandFlags`. Declare flags via struct tags (`flag`, `short`, `desc`, `default`, `enum`, `required`).
- Every leaf (no `Children`) must declare an `Output` (`*CommandOutput[T]`) with `TextDescription`, at least one `Examples` entry, and a `JQExample` that includes `--jq`. Use `JSONAny` for free-shape JSON, `JSONUndefined` for raw passthrough; set `JSONArrayStreamed: true` for commands that emit a stream of records.
- An example that does not fit help's width is rejected at build time. Split it into `CommandLines` (instead of `Command`) at argument boundaries, never inside a quoted argument; help adds the trailing `\` and the indent.
- Use `ctx.Output*` for stdout, `ctx.Log*` (or `VerboseLog*` behind `--verbose`) for stderr; never mix the two. `--output` controls stdout only.
- Return typed errors (`cmd.NewErrUsage`/`NewErrAuth`/...) so the framework maps them to the right exit code. New exit codes go in `Command.Errors` via `ErrorDescOf[*ErrFoo]()`.
- Under `--output json`/`jsonl` the framework writes a `cmd.JSONErrorEnvelope` to stdout for a failed command, in addition to the stderr message. Call `ctx.SuppressJSONError()` before returning if the payload already written reports the failure itself.
- Before prompting, check `ctx.IsInteractive()` and fail fast otherwise: the CLI never prompts in non-TTY contexts.
- Internal (`internal/cmd/`): runner registered in `init()` via `Register("parent child", runner)`; path and flag type must match.
- Parents (commands with subcommands) are not executable: no run function, no `Flags`.
- Avoid shorthand flags and positional args unless really needed.
  - `volume` is the exception: it addresses a file tree, so refs are positional and shorthands follow the unix namesakes.
- Enum values are `lowercase-kebab-case`.
- Tests: `command.<name>_test.go` (package `cmd_test`); name `Test_ParentCmd_SubCmd_WhatThisTests` (e.g. `Test_API_Management_DefaultGET`).
- JSONL preserves JSON's response structure without indentation; only explicitly streamed arrays (`JSONArrayStreamed: true`, `NewJSONArrayWriter`) emit one record per line.
- Wrap non-`omitempty` slices the CLI builds for JSON output (such as a list's `Items`) in `normalizeJSONSlice`, so an empty result prints `[]`, not `null`.

## End-to-end tests

E2e tests live in `internal/e2e-tests/`, their own Go module, and run against a live Baseten environment. They fail without `BASETEN_E2E_TEST_API_KEY` and `BASETEN_E2E_TEST_REMOTE_URL`. CI runs them on every OS when those secrets are set.

- Keep them fast and high-level smoke only. Flag permutations belong in unit tests.
- Run the CLI as a user would, through `e2eEnv`, which runs the binary built from this checkout as a subprocess. The tests cannot import the CLI's packages.
- Every test runs in parallel. Never change the test process's environment or working directory. Set env on the `e2eEnv` instead.
- Tests must be idempotent and clean up what they create, using unique names so parallel and repeated runs don't clash.
- Do not assume specific orgs, models, or other state exists. Create or look it up.
- Mark phase boundaries of a long test with `step`, and run with `-v` (as CI does) so a stuck run is attributable.
- Grid tests run each harness, so Claude Code, Codex, OpenCode 1, Pi, Oh My Pi (omp), Node, and Bun 1.4.4 or later must be on `PATH`, and `BASETEN_TEST_OPENCODE2` must name an OpenCode 2 executable.

```bash
BASETEN_E2E_TEST_API_KEY=... \
BASETEN_E2E_TEST_REMOTE_URL=... \
BASETEN_TEST_OPENCODE2=... \
    go -C internal/e2e-tests test -v -parallel 32 ./...
```

## Releasing

Start every release with [`scripts/release.sh`](scripts/release.sh). It saves a draft GitHub release, then tags the commit and pushes the tag. The tag runs the [release workflow](.github/workflows/release.yml), which builds the binaries and signs the Windows ones. The [publish workflow](.github/workflows/publish.yml) then checks that the tag, the pre-release checkbox, and the title agree. After approval, it attaches the binaries, publishes the release, and updates the [Homebrew tap](https://github.com/basetenlabs/homebrew-baseten).

Run the script with `--dry-run` first to check the release without creating anything. Without `--yes`, it asks for confirmation before creating anything. The workflows' own steps live in [`.github/scripts`](.github/scripts/README.md); only CI runs those.

Never publish the draft yourself. Releases are immutable: once published, nothing can be attached, so a release published without its binaries stays that way, and its version can't be reused.

#### Approval

Every release, stable or RC, needs approval from a designated release approver other than the person who started it. Nothing is attached or published until then. GitHub's notifications are easy to miss, so when the publish workflow's run is waiting for approval, a few minutes after the tag is pushed, send its link to an approver directly.

To approve, open the publish workflow's run, select **Review deployments**, then `release`, and approve. Approvers may decline a release, for example when something on `main` isn't ready. A declined release stays an unpublished draft. If the publish job fails after the release is published, for example while updating the tap, select **Re-run failed jobs**: it carries on only if the published release still matches what was checked.

#### Stable releases

Only release approvers can start stable releases.

1. Write everything above `## What's Changed` in the format below to a file, then start the release from `main`:

   ```sh
   scripts/release.sh vX.Y.Z --notes-file highlights.md
   ```

   The script appends GitHub's generated notes (What's Changed and Full Changelog) without the New Contributors section.

1. Get it [approved](#approval).
1. Merge the README PR that the workflow automatically opens. Until the README links the new release, CI fails on every PR.

Both the `baseten` and `baseten-rc` Homebrew formulas move to the new release.

Release notes start with hand-written highlights, followed by GitHub's generated notes.

```markdown
Download binaries below or see [README](https://github.com/basetenlabs/baseten-cli) for install

## Highlights

#### New commands

- `baseten <command>` to <what it does>.

#### Command updates

- `baseten <command>` <what changed>.

## What's Changed
...
```

Highlights describe user-visible changes per command, briefly. Leave out internal changes such as tests and CI, and omit an empty subsection. Notable changes that deserve more than a bullet, such as a new feature area or a breaking change, can get their own `####` subsection above New commands.

#### Release candidates

Anyone with write access can cut a release candidate for teams that need a build before the next stable release.

1. Start it from a commit on any pushed branch (`HEAD` unless you pass `--commit`):

   ```sh
   scripts/release.sh vX.Y.Z-rc.N --notes "For <team>: <purpose>" [--commit <commit>]
   ```

   It's marked as a pre-release and titled `[UNSTABLE] vX.Y.Z-rc.N`.

1. Get it [approved](#approval).

Release candidate notes have no required format, but must state the purpose of the candidate, such as which team needs it and for what.

Only the `baseten-rc` Homebrew formula moves (`brew install baseten-rc`, which conflicts with `baseten`). Repository admins may contact RC builders and confirm RCs can be removed once they are no longer needed.

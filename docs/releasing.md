# Releasing

Releases are cut from `main` by pushing a `vX.Y.Z` tag. The
[release workflow](../.github/workflows/release.yml) then runs the CI checks
and publishes everything; nothing is pushed by hand.

| Published | Where |
|---|---|
| `michalondrejka/conduit:X.Y.Z`, `:X.Y`, `:latest` (amd64 + arm64, with SBOM and provenance) | Docker Hub |
| `michalondrejka/conduit-compose:X.Y.Z`, `:latest` (the image pinned to `X.Y.Z`) | Docker Hub |
| GitHub Release `vX.Y.Z`, notes taken from `CHANGELOG.md` | GitHub |

The version is stamped into the binary at build time
(`internal/buildinfo.Version`); builds outside the release report `dev`.

## One-time setup

1. Docker Hub → Account settings → Personal access tokens → create one with
   **Read, Write & Delete** scope. Delete is needed because the preview
   workflow removes a PR's preview tags when the PR closes.
2. Add it and your Docker Hub user name as repository secrets:

   ```
   gh secret set DOCKERHUB_USERNAME --body michalondrejka
   gh secret set DOCKERHUB_TOKEN
   ```

   (`gh secret set DOCKERHUB_TOKEN` prompts for the value; or GitHub →
   Settings → Secrets and variables → Actions.)
3. GitHub → Settings → Rules: a ruleset for `main` that blocks direct pushes
   and requires a pull request with the **CI** checks passing (Go, Stylesheet
   up to date, Docker image builds). Optionally add one for tags `v*` that
   only you can create.

## While developing

CI requires at least **90% statement coverage** across all packages, not
counting `cmd/conduit` (startup wiring) and test helpers. The run summary
lists coverage per package. To check locally:

```
go test -coverprofile=cover.out ./...
grep -vE '^github.com/MichalOndrejka/conduit/(cmd/conduit|internal/rag/ragtest|internal/buildinfo|internal/eval)/' cover.out > cover.gate.out
go tool cover -func=cover.gate.out | tail -1
```

(`internal/eval` exists only locally, so it is left out here too.)

Every user-visible change adds an entry to `## [Unreleased]` in
`CHANGELOG.md`, under the one heading it belongs to. The headings, their
order and their meaning are in the comment at the top of the file;
`go run ./cmd/changelog check` (also run by CI) rejects anything else.

Put under **Upgrade notes** anything a user must do or will notice on
upgrade: a re-sync or re-embed (an `indexFormat` bump, a new chunk layout),
a renamed or removed MCP tool or filter, a renamed setting, an env var that
changed.

## Preview builds

Every pull request from a branch of this repository gets a preview build to
test before merging. Once CI passes on the PR, the
[preview workflow](../.github/workflows/preview.yml) publishes:

| Tag | What |
|---|---|
| `michalondrejka/conduit:X.Y.Z-<sha>` | The image for the PR's newest commit (amd64 + arm64), reporting the same `X.Y.Z-<sha>` as its version. `X.Y.Z` is the latest release (`0.0.0` before the first one), `<sha>` the commit's short hash, e.g. `1.2.0-84757e6` |
| `michalondrejka/conduit-compose:X.Y.Z-<sha>` | The compose file with the image pinned to that tag |

It comments on the PR with the commands to run the preview. Either it replaces
the installed stack (same data), or it runs next to it with
`-p conduit-prN` and its own port and data. Each new push to the PR gets a
new tag, and the PR's older preview tags are then deleted, so Docker Hub only
holds the newest preview of each PR. When the PR is merged or closed, that one
is deleted too. `:latest` and the release tags are never touched.

Workflow-run triggers use `main`'s copy of `preview.yml`, so a change to it
takes effect only once it is merged.

## From an issue to a preview with Claude

[`claude.yml`](../.github/workflows/claude.yml) runs Claude Code on GitHub's
runners:

1. Write an issue and mention `@claude` in it, or comment `@claude implement
   this` on it.
2. Claude implements it on a `claude/…` branch (following `CLAUDE.md`), pushes
   the branch and comments with a link for opening the PR.
3. Open the PR. CI runs, then the preview workflow publishes a preview
   image (`conduit:X.Y.Z-<sha>`) and comments with how to run it.
4. Test the preview. To have Claude change something, comment `@claude …` on
   the PR. Each push produces a new preview and deletes the previous one.
5. Merge. The preview tags are deleted.

One-time setup:

1. Install the Claude GitHub App on this repository:
   <https://github.com/apps/claude>. Its token is used for Claude's pushes, so
   CI and the preview run on them.
2. On your PC, run `claude setup-token` and save the token as the repository
   secret `CLAUDE_CODE_OAUTH_TOKEN`. Claude's usage counts against your
   Claude subscription.

## Cutting a release

1. Pick the version: while on `0.x`, bump the minor for anything breaking or
   notable and the patch for fixes only. From `1.0.0` on, breaking changes to
   the MCP tools, the export file or the data folder need a major bump.
2. Run the local checks the CI can't: the synthetic eval.
3. `main` only accepts pull requests. On a branch, move `[Unreleased]` to the
   new version (dated today), then commit, push and open a PR:

   ```
   git switch -c release/1.2.0
   go run ./cmd/changelog release 1.2.0
   git commit -am "Release 1.2.0"
   git push -u origin release/1.2.0
   ```

4. Once CI is green and the PR is merged, tag the merged commit on `main`
   and push the tag:

   ```
   git switch main
   git pull --ff-only
   git tag -a v1.2.0 -m "Conduit 1.2.0"
   git push origin v1.2.0
   ```

5. Watch the **Release** workflow (`gh run watch`). It refuses a tag that is
   not on `main` or has no `CHANGELOG.md` entry.

If a release fails part-way, fix the cause on `main` and release the next
patch version; don't move a tag that was already pushed.

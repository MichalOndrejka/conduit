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
   **Read & Write** scope.
2. Add it and your Docker Hub user name as repository secrets:

   ```
   gh secret set DOCKERHUB_USERNAME --body michalondrejka
   gh secret set DOCKERHUB_TOKEN
   ```

   (`gh secret set DOCKERHUB_TOKEN` prompts for the value; or GitHub →
   Settings → Secrets and variables → Actions.)
3. Optional: GitHub → Settings → Rules → add a ruleset for `main` that
   requires the **CI** checks to pass, and one for tags `v*` that only you can
   create.

## While developing

Every user-visible change adds an entry to `## [Unreleased]` in
`CHANGELOG.md`, under the one heading it belongs to. The headings, their
order and their meaning are in the comment at the top of the file;
`go run ./cmd/changelog check` (also run by CI) rejects anything else.

Put under **Upgrade notes** anything a user must do or will notice on
upgrade: a re-sync or re-embed (an `indexFormat` bump, a new chunk layout),
a renamed or removed MCP tool or filter, a renamed setting, an env var that
changed.

## Cutting a release

1. Pick the version: while on `0.x`, bump the minor for anything breaking or
   notable and the patch for fixes only. From `1.0.0` on, breaking changes to
   the MCP tools, the export file or the data folder need a major bump.
2. Run the local checks the CI can't: the synthetic eval.
3. Move `[Unreleased]` to the new version, dated today, and commit:

   ```
   go run ./cmd/changelog release 1.2.0
   git commit -am "Release 1.2.0"
   git push
   ```

4. Once CI on that commit is green, tag it and push the tag:

   ```
   git tag -a v1.2.0 -m "Conduit 1.2.0"
   git push origin v1.2.0
   ```

5. Watch the **Release** workflow (`gh run watch`). It refuses a tag that is
   not on `main` or has no `CHANGELOG.md` entry.

If a release fails part-way, fix the cause on `main` and release the next
patch version; don't move a tag that was already pushed.

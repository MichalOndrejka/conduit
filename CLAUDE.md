# Conduit: notes for AI agents

## Git workflow

`main` is protected by a GitHub ruleset. Pushing to it directly is rejected.
Every change reaches `main` through a pull request, and the PR can only merge
once the CI checks pass: **Go**, **Stylesheet up to date** and
**Docker image builds** (`.github/workflows/ci.yml`).

### Starting work

1. Before editing, run `git branch --show-current`.
2. For a new feature or fix, branch from an up-to-date `main`:

   ```
   git switch main
   git pull --ff-only
   git switch -c <type>/<short-name>
   ```

   `<type>` is one of `feature`, `fix`, `docs` or `chore`. Write
   `<short-name>` in kebab-case, for example `feature/search-filters` or
   `fix/ado-tag-resolve`.
3. Keep one topic per branch. If the user asks for something unrelated to
   the current branch, ask whether it goes on its own branch off `main`
   before writing any code.

### While working

- Add an entry under `## [Unreleased]` in `CHANGELOG.md` for every
  user-visible change, under the heading it belongs to. The allowed headings
  are listed at the top of that file.
- If you changed templates or CSS, run `npm run build:css` and commit the
  rebuilt `internal/web/static/app.css`.
- Before committing, run the checks CI runs:

  ```
  gofmt -l cmd internal        # must print nothing
  go vet ./...
  go test ./...                # CI also runs -race (needs cgo, missing on the user's Windows PC)
  go run ./cmd/changelog check
  ```

- CI fails below **90% statement coverage**, leaving out `cmd/conduit` and
  test helpers. New or changed code comes with tests. Check the total with the
  coverage commands in `docs/releasing.md` ("While developing").

### Committing and opening the PR

- Commit only when the user asks. "Commit" means commit on the current
  branch. If that branch is `main`, create a branch first, because `main`
  can't be pushed.
- Push only when the user asks: `git push -u origin <branch>`.
- Open the PR with `gh pr create --base main` if `gh` is installed.
  Otherwise give the user this link:
  `https://github.com/MichalOndrejka/conduit/compare/main...<branch>?expand=1`
- In the PR description, say what changed, why, and how it was tested.
- Once CI passes on the PR, `.github/workflows/preview.yml` publishes a
  preview image `michalondrejka/conduit:X.Y.Z-<sha>` (latest release plus
  the commit) and comments on the PR with how to run it. The user tests that
  preview before merging. A newer push replaces it, and it is deleted when the
  PR closes. See "Preview builds" in `docs/releasing.md`.
- Never merge a PR, never force-push `main`, and never try to get around
  the ruleset. The user merges.

### When running in GitHub Actions

When you are started by an `@claude` mention (`.github/workflows/claude.yml`),
the mention counts as the request to commit and push. The action names the
branch itself (`claude/…`), so that replaces the `<type>/<short-name>`
convention above. Run the checks above before pushing. Everything else
applies: CHANGELOG entry, one topic per branch, and never merge.

`internal/eval/` is not in the repository, so the synthetic eval can't run
there. If the change affects search or indexing, say so in your reply. The user
tests those changes on the PR's preview build.

### After the merge

```
git switch main
git pull --ff-only
git branch -d <branch>
```

## Releasing

Follow `docs/releasing.md`. The release commit (`changelog release X.Y.Z`)
also goes through a branch and PR. Tag `vX.Y.Z` only after that PR is merged,
and tag the merged commit on `main`. Never create or push a tag unless the
user asks.

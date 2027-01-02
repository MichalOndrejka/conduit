# Conduit: notes for AI agents

Conduit is a local RAG and MCP server: it syncs Azure DevOps and GitHub into
Qdrant and serves search tools to agents. It is one Go binary with a
server-rendered web UI (`html/template`, Tailwind 3, plain JavaScript).

If a fact here conflicts with the code or CI, trust the code and fix this file.

## Commands

```
go test ./internal/<package>    # while working: the package you changed
go test -run '^TestName$' ./internal/<package>
npm run build:css               # after changing templates or input.css
```

Before committing, run what CI runs:

```
gofmt -l cmd internal           # must print nothing
go vet ./...
go test ./...                   # CI adds -race (needs cgo, missing on the user's Windows PC)
go run ./cmd/changelog check
```

CI also fails below **90% statement coverage**, leaving out `cmd/conduit` and
test helpers. The local coverage commands are in `docs/releasing.md` ("While
developing").

Never start the app with a bare `go run ./cmd/conduit`: it opens the user's
real data folder and Qdrant, and drops every collection if the embedding
settings differ. Use the isolated setup in `.claude/rules/ui.md`.

## Read before changing

Claude Code loads these when it opens a matching file. With any other tool,
read the matching one first.

| Area | Rules |
|---|---|
| Any Go code or test | `.claude/rules/go.md` |
| MCP tools, sources and live provider reads (`internal/mcptools`, `internal/sources`, `internal/sourcemgmt`) | `.claude/rules/mcp-and-sources.md` |
| Indexing and sync (`internal/rag`, `internal/syncsvc`, `internal/embedstate`) | `.claude/rules/indexing.md` |
| Web UI (`internal/web`) | `.claude/rules/ui.md` |

## Working rules

- Make the smallest change that solves the task. Reuse what the package
  already has before adding a helper, and leave unrelated code alone.
- Ask before adding a dependency, or changing the CI, release or Docker setup.
- Don't edit `internal/web/static/app.css` by hand. It is generated.
- Never print, copy or commit `.env`, `.secret_key`, `credentials.enc.json` or
  a real token.
- Fix the cause of a failing check. Don't skip a test, lower the coverage
  minimum or loosen an assertion to get it passing.
- When you finish, say which checks you ran and what they printed, and name
  any you skipped.

## Git workflow

`main` is protected by a GitHub ruleset. Every change reaches it through a
pull request, which can merge only once the CI checks pass: **Go**,
**Stylesheet up to date** and **Docker image builds**.

### Branches

- Run `git branch --show-current` before editing.
- Branch a new feature or fix from an up-to-date `main`:

  ```
  git switch main
  git pull --ff-only
  git switch -c <type>/<short-name>
  ```

  `<type>` is `feature`, `fix`, `docs` or `chore`; `<short-name>` is
  kebab-case, for example `fix/ado-tag-resolve`.
- Keep one topic per branch. If the user asks for something unrelated to the
  current branch, ask whether it goes on its own branch off `main` before
  writing any code.
- After the merge: `git switch main`, `git pull --ff-only`,
  `git branch -d <branch>`.

### Changelog

Every user-visible change adds an entry under `## [Unreleased]` in
`CHANGELOG.md`. The allowed headings and the writing style are in the comment
at the top of that file.

### Commits and pull requests

- Commit only when the user asks, on the current branch. If that is `main`,
  create a branch first.
- Push only when the user asks: `git push -u origin <branch>`.
- Open the PR with `gh pr create --base main` if `gh` is installed. Otherwise
  give the user
  `https://github.com/MichalOndrejka/conduit/compare/main...<branch>?expand=1`.
- The PR description says what changed, why, and how it was tested.
- Once CI passes, `preview.yml` publishes a preview image and comments on the
  PR with how to run it. The user tests that before merging ("Preview builds"
  in `docs/releasing.md`).
- Never merge a PR, force-push, or try to get around the ruleset. The user
  merges.

## Releasing

Follow `docs/releasing.md`. The release commit (`changelog release X.Y.Z`)
also goes through a branch and PR. Tag `vX.Y.Z` only after that PR is merged,
and tag the merged commit on `main`. Never create or push a tag unless the
user asks.

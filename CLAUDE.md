@AGENTS.md

## Claude Code

- `.claude/settings.json` runs two hooks: one formats each Go file after an
  edit, the other blocks commits on `main`, pushes to `main`, force-pushes and
  `gh pr merge`. If the git guard blocks a command, change the plan. Don't
  reword the command to get past it.
- `docs/agent-config.md` explains why this setup looks the way it does. Read
  it before changing these instruction files.

### When running in GitHub Actions

When you are started by an `@claude` mention (`.github/workflows/claude.yml`),
the mention counts as the request to commit and push. The action names the
branch itself (`claude/…`), so that replaces the `<type>/<short-name>`
convention. Run the pre-commit checks before pushing. Everything else applies:
CHANGELOG entry, one topic per branch, and never merge.

`internal/eval/` is not in the repository, so the synthetic eval can't run
there. If the change affects search or indexing, say so in your reply. The user
tests those changes on the PR's preview build.

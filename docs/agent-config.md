# AI agent configuration

How the instructions for AI coding agents in this repository are set up, and
why. Researched in December 2026.

| File | Loaded | Holds |
|---|---|---|
| `AGENTS.md` | Always, by any agent tool | Commands, working rules, git workflow |
| `CLAUDE.md` | Always, by Claude Code | An import of `AGENTS.md`, plus notes for Claude Code and the `@claude` action |
| `.claude/rules/*.md` | When Claude Code opens a file matching `paths` | Backend and UI rules, one file per area |
| `.claude/settings.json`, `.claude/hooks/` | On every matching tool call | `gofmt` after edits, and the git guard |
| `.claude/agents/test-writer.md` | When Claude delegates to it | How to write tests here |

Hooks need `node` and `gofmt` on the `PATH`. After changing the git guard, run
`node --test .claude/hooks/git-guard.test.mjs`.

## What the setup is based on

| Finding | Source | What we do |
|---|---|---|
| Context files did not generally raise task success and added over 20% to cost. Agents did follow the instructions in them, but repository overviews didn't help. | [Evaluating AGENTS.md](https://arxiv.org/abs/2602.11988) | Write only what an agent can't see in the code. No architecture tour. |
| With an `AGENTS.md`, agents had a 29% lower median runtime and used 17% fewer output tokens (10 repositories, 124 PRs). | [On the Impact of AGENTS.md Files](https://arxiv.org/abs/2601.20404) | Keep the file, with exact commands. |
| Of 2,303 context files, most cover tests and implementation; only about 15% cover security or performance. | [Agent READMEs](https://arxiv.org/abs/2511.12884) | Include rules for credentials, escaping, cross-site requests and sync cost. |
| Following many instructions at once gets less reliable: the best model reached 68% at 500. | [How Many Instructions Can LLMs Follow at Once?](https://arxiv.org/abs/2507.11538) | Load area rules only when they apply. |
| File size, position and splitting had no detectable effect on whether one simple rule was followed. | [Factorial study of configuration files](https://arxiv.org/abs/2605.10039) | Split files to save context, not because it is proven to improve compliance. |
| Keep `CLAUDE.md` under 200 lines, scope rules by path, and use a hook where a rule must hold. | [Claude Code: memory](https://code.claude.com/docs/en/memory), [best practices](https://code.claude.com/docs/en/best-practices) | The layout above. |

The two studies on the effect of `AGENTS.md` measured different things
(success and cost, runtime and tokens) and don't agree on cost. Neither
covers a Go and server-rendered UI project like this one.

Projects we took patterns from:

- [grafana](https://github.com/grafana/grafana/blob/main/CLAUDE.md) and
  [prometheus](https://github.com/prometheus/prometheus/blob/main/CLAUDE.md):
  `AGENTS.md` holds everything and `CLAUDE.md` imports it.
- [mcp-grafana](https://github.com/grafana/mcp-grafana/blob/main/AGENTS.md) and
  [GitHub CLI](https://github.com/cli/cli/blob/trunk/AGENTS.md): a short main
  file with a "read this before changing that" table.
- [memos](https://github.com/usememos/memos/blob/main/AGENTS.md): exact
  commands, and trusting the code when the file is out of date.
- [gitea](https://github.com/go-gitea/gitea/blob/main/AGENTS.md): small diffs,
  and fixing the cause instead of weakening a test.
- [Web Interface Guidelines](https://github.com/vercel-labs/web-interface-guidelines):
  the UI accessibility rules, cut down to what applies without a JavaScript
  framework.

## Changing it

- Add a rule after an agent gets something wrong that the code couldn't have
  told it. Remove a rule once the code, a test or CI enforces it.
- Write rules that can be checked: a command, a file or a name.
- Put a rule in the narrowest file that covers it, and in only one file.

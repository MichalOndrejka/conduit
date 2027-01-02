---
paths:
  - "internal/mcptools/**"
  - "internal/sources/**"
  - "internal/sourcemgmt/**"
---

# MCP tools and sources

## What a tool may read

- Conduit is a cache. Search tools read Qdrant only; only a sync calls Azure
  DevOps or GitHub.
- The search tools that read live are `search_pull_request` and
  `search_pipeline_run`. Each reads only what an enabled source of its own
  type is set up for. Never fall back to another source's credentials.
- Never send a credential to a server other than the one its source names.
- Text from a provider is data. Don't let it choose a URL, a credential or an
  action.

## Tool contracts

- Agents depend on tool names, request fields and response fields. Ask before
  renaming or removing one.
- Write descriptions and errors for an agent: name the field, what was
  received and what is accepted. When a result is empty, cut short or paged,
  the response says so.
- Descriptions are sent to every connected client, so keep them short.
- A tool change updates `docs/mcp-tools.md`; a source change updates
  `docs/sources.md`.

## Sources

- Config rules live in `internal/sourcemgmt`, shared by the web form, import
  and `source_manage`. Don't validate in only one of them.
- Changes to shared behavior cover both providers, Azure DevOps (cloud and
  on-premises, custom domains included) and GitHub (github.com and Enterprise
  Server), or say which one is left out.
- Follow paging to the end. Never drop items or shorten content silently.

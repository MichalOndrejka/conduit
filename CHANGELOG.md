# Changelog

All notable changes to Conduit. Versions follow [semantic versioning](https://semver.org).
The structure is fixed and checked in CI (`go run ./cmd/changelog check`); see
[docs/releasing.md](docs/releasing.md).

<!--
Add each change under [Unreleased], under the one heading it belongs to.
Use only these headings, in this order, and only when they have entries:

### Upgrade notes   what a user must do or will notice when upgrading:
                    a re-sync or re-embed, a renamed or removed MCP tool,
                    a setting to check. Omit if upgrading needs nothing.
### Added           new features
### Changed         changes to existing behaviour
### Deprecated      still works, will be removed in a later release
### Removed         features removed in this release
### Fixed           bug fixes
### Security        vulnerability fixes

Each entry is one "- " bullet, written for users (what changed for them,
not how the code changed), one sentence where possible. Continuation lines
are indented two spaces.
-->

## [Unreleased]

### Upgrade notes

- The default Max input tokens is now 512, the limit of `nomic-embed-text-v2-moe`. A setup that never saved the Embedding settings re-embeds its sources on the next sync; one that saved 8192 keeps it, so set it to 512 in Settings → Embedding if you use that model.

### Added

- Releases are versioned: the version shows in the sidebar, in `/health`, in the MCP server info and with `conduit version`.
- Docker images are published for amd64 and arm64 under `X.Y.Z`, `X.Y` and `latest`, with a matching versioned compose file.

### Changed

- `experience_retrieve` now pages like the search tools: it takes a required `page` instead of `top_k`, returns 5 entries per page with `page` and `has_more`, and says when you've paged past the last entry.
- Errors in the UI (failed syncs, Settings → Verify, source preview and the branch and type pickers) now say what went wrong and what to do, such as lowering Max input tokens, pulling a missing model or checking a credential; the original error is in the tooltip.

### Fixed

- The default Max input tokens was 8192, but `nomic-embed-text-v2-moe` accepts only 512, so long chunks failed to embed.
- Lowering Max input tokens in Settings now takes effect on the next sync; before, chunks kept their old size until a restart and were cut short when embedded.

### Security

- Built with Go 1.27.4, which fixes an HTTP server crash in the standard library (GO-2026-6859).

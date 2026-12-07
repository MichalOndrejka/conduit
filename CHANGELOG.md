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

### Added

- Releases are versioned: the version shows in the sidebar, in `/health`, in the MCP server info and with `conduit version`.
- Docker images are published for amd64 and arm64 under `X.Y.Z`, `X.Y` and `latest`, with a matching versioned compose file.

### Security

- Built with Go 1.27.4, which fixes an HTTP server crash in the standard library (GO-2026-6859).

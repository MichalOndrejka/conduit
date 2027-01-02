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

- `EMBEDDING_CONCURRENCY` and `PREPROCESSING_CONCURRENCY`, and `embedding.concurrency` and `preprocessing.concurrency` in `config.json`, are removed and ignored: the picker beside **Sync All** now sets each sync's embedding and preprocessing calls at once too. Remove them from your compose file or `.env`, and set `OLLAMA_NUM_PARALLEL` to match the picker.
- The default Max input tokens is now 512, the limit of `nomic-embed-text-v2-moe`. A setup that never saved the Embedding settings re-embeds its sources on the next sync; one that saved 8192 keeps it, so set it to 512 in Settings → Embedding if you use that model. Saving that change drops the embeddings of every source and every experience memory, and you then re-sync every source.
- `search_pull_request` and `search_pipeline_run` now read only what a Pull Request or Pipeline Run source is set up for. If agents open pull requests or runs by link through another source's credentials, add a Pull Request source for each such repository and a Pipeline Run source for each such pipeline.
- Azure DevOps sources with **Verify SSL** off now use `HTTPS_PROXY` like every other source. If you set that variable and your server is reached without the proxy, add the server to `NO_PROXY`.

### Added

- The vector map has a **Clusters** view beside **Linear**: a UMAP projection that places each vector next to the ones most similar in meaning, so topics form separate groups. It is computed in the background on the first visit and kept until a sync changes the data. While it computes you can watch it: points pop in as their neighbours are found, then drift into their clusters.
- On phones and narrow windows a top bar with a menu button opens the pages, the theme switch and the version; before, there was no navigation at all.
- Releases are versioned: the version shows in the sidebar, in `/health`, in the MCP server info and with `conduit version`.
- Docker images are published for amd64 and arm64 under `X.Y.Z`, `X.Y` and `latest`, with a matching versioned compose file.
- The Experience page has a search box that finds experiences by meaning, as `experience_retrieve` does, best match first, in pages of 20. The page also shows the day each experience was stored.
- A picker beside **Sync All** sets how many sources sync at once, 1 to 8 (default 4), and how many embedding and preprocessing calls each of them makes at once. It is saved as `sync.parallel` and applies at once, also to syncs already queued.

### Changed

- Agents can read pull requests only of a repository with an enabled Pull Request source, and pipeline runs only of a pipeline an enabled Pipeline Run source covers. Before, a link to any pull request or run in the same organization or server was read with whichever source's credentials fitted, and a disabled source still gave access.
- On the vector map the mouse wheel zooms, at the cursor, and dragging with the left or middle mouse button moves the map. Before, the wheel only scrolled and zooming needed Ctrl.
- The vector map samples each source's vectors at random (with Qdrant 1.11 or later) instead of taking the first 200 by ID, so a large source is shown fairly. Both views show the same sample.
- Errors in the UI (failed syncs, Settings → Verify, source preview and the branch and type pickers) now say what went wrong and what to do, such as lowering Max input tokens, pulling a missing model or checking a credential; the original error is in the tooltip.
- Changing Max input tokens, in Settings or with `EMBEDDING_MAX_INPUT_TOKENS`, now drops the embeddings of every source and every experience memory and marks the sources for re-index, as changing the model or dimensions does. Before, the old embeddings stayed and the sources list didn't show they needed a re-sync.
- Saving a change to the embedding base URL, model, dimensions or max input tokens in Settings now asks for confirmation first, because it drops every source embedding and experience memory.
- A repository source's folder tree on its items page now starts collapsed, showing only the top-level folders until you open one.
- Source types now have one name everywhere, matching their search tools: Backlog, Requirement, Source Code, Test Code, Documentation, Commit, Pipeline Run and Pull Request. The Sources page used to show the raw type key (`CODE`, `COMMIT-HISTORY`), and the type picker, Settings, messages and docs used plurals (Requirements, Commit History, Pipeline Runs, Pull Requests). Stored types, the export file and the `source_manage` `type` values are unchanged.

### Fixed

- A failed save, delete or switch of a source, or a failed save in Settings, showed a bare technical error on an empty page. It now says what went wrong and what to do, and the source form keeps what you filled in.
- Settings that couldn't be written to `config.json` were used anyway until the next restart; they now stay as they were.
- Changing Settings during a sync or a search could make it use a mix of old and new values.
- Azure DevOps sources with **Verify SSL** off ignored the corporate proxy (`HTTPS_PROXY`).
- Settings reported "deleted" or "cleared" for all experiences, source embeddings and experience embeddings even when Qdrant refused. It now says the action failed, and sources keep their status if nothing was dropped.
- Deleting an experience that Qdrant couldn't delete looked like nothing happened; the Experience page now says it failed.
- Pages work better with a keyboard and a screen reader: every field is tied to its label, messages are announced, switches and tiles show the keyboard focus, and the source preview keeps the focus inside while it is open.
- Error, warning and success messages in the corner were nearly unreadable in light mode, and secondary text was too faint in dark mode.
- Text shortened in error messages, previews and charts no longer ends in a broken character when the cut falls on an accented letter.
- The info icons sit centred on the text beside them; they sat a few pixels low, more beside headings.
- Zooming in on the vector map no longer enlarges the points until they cover each other: they keep their size and spread apart.
- Repository files saved in UTF-16, UTF-32 or a legacy code page (such as Windows-1250, Windows-1251 or Shift_JIS) are now read and indexed instead of being skipped as binary. Each file's encoding is detected on its own, from its content.
- The default Max input tokens was 8192, but `nomic-embed-text-v2-moe` accepts only 512, so long chunks failed to embed.
- Lowering Max input tokens in Settings now takes effect on the next sync; before, chunks kept their old size until a restart and were cut short when embedded.
- If Settings couldn't drop the old embeddings after an embedding change (for example, Qdrant was unreachable), it reported them as dropped and never tried again. It now shows an error, keeps the sources marked for re-index, and retries on the next save or restart.
- A sync with an embedding model of another vector size emptied the source type's collection before it fetched anything, so a sync that then failed left every source of that type with no embeddings. The collection is now replaced only after every embedding of the sync has succeeded.
- Sync All could run more syncs at once than the limit, such as 5 with a limit of 4, when a sync was already running, such as one started from a source's Sync button or by saving a source with Save & sync. All syncs now count against the one limit, and the ones waiting show as queued.
- The Experience page didn't list the newest experiences first: it sorted each page on its own, so with more than 20 stored, a new one usually landed on a later page and looked as if it had never been saved. It now lists the newest first across every page, and shows an error instead of an empty list when Qdrant can't be read.
- Reloading the Sources page during a sync restarted the banner's elapsed time from 0. The server now keeps when the current syncs began, so the time carries on across reloads and in every open tab.
- A sync no longer fails with "payload is larger than allowed" when a commit changes thousands of files or a document has thousands of chunks: data is now sent to Qdrant in requests limited by size (8 MB) instead of by number of chunks.

### Security

- The Settings page no longer sends the saved Qdrant API key to the browser. Leave the field empty to keep the key or use **Remove key** to delete it; a different server needs its own key, so a mistyped URL never receives the saved one.
- An Azure DevOps source's API key and custom headers are no longer passed on when the server redirects to another host.
- Built with Go 1.27.5, which fixes vulnerabilities in the standard library, among them an HTTP server crash (GO-2026-6859) and excessive CPU and memory use when handling HTTP requests and JSON (GO-2026-7037, GO-2026-7038, GO-2026-7039, GO-2026-7051).

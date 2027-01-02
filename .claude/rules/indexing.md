---
paths:
  - "internal/rag/**"
  - "internal/syncsvc/**"
  - "internal/syncctl/**"
  - "internal/embedstate/**"
---

# Indexing and sync

- If you change how a document becomes points (payload keys, chunk layout,
  headers), bump `indexFormat` in `internal/rag/incremental.go` and update
  `TestPointLayoutPinnedToIndexFormat`. Never update that test alone.
- Commit history is indexed in full. No size caps, truncation or silent skips.
  A commit that can't be fetched fails the sync and leaves the old index as it
  was.
- A sync may skip a fetch only on a content-addressed key, such as a git SHA.
  Never skip on a timestamp or revision number.
- Sync state lives in the Qdrant payload, and a sync must recover by itself
  from a crash, a cancel or outside changes. Don't add a "full resync" button
  as the answer to an edge case.
- Embedding and LLM calls dominate the cost of a sync. Say so if a change adds
  calls or makes unchanged documents embed again.
- Changes here affect search quality, which unit tests don't measure. The
  synthetic eval (`internal/eval`) exists only on the user's PC; if it isn't
  there, say that it wasn't run.
- A change that makes users re-sync or re-embed goes under **Upgrade notes**
  in `CHANGELOG.md`.

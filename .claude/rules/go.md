---
paths:
  - "**/*.go"
  - "go.mod"
---

# Go

- Prefer the standard library: `net/http`'s `ServeMux` for routes, `log` for
  logging, `testing` for tests. No web framework, ORM or assertion library.
- `cmd/conduit/main.go` only wires things together. Logic goes in `internal/`,
  where it can be tested.
- `internal/web` and `internal/mcptools` are the two front ends and don't
  import each other. A rule both need goes in a shared package, as
  `internal/sourcemgmt` does for source configs.
- Pass `ctx` as the first argument to anything that does I/O, and use it. Use
  `context.Background()` only for work that must outlive the request, and say
  why in a comment.
- Add context to errors with `fmt.Errorf("reading the source state: %w", err)`.
  Never drop an error silently.
- Every goroutine needs an owner and a way to stop. Guard shared state; CI
  runs the race detector and your local run may not.
- Close response bodies, and set a timeout on calls to other services.
- Comments explain why, or a constraint the code can't show.

## Tests

- New or changed behavior comes with tests, in `<file>_test.go` beside the
  code. A bug fix starts with a test that fails without the fix.
- Fake HTTP services with `httptest.NewServer`, and Qdrant with
  `internal/rag/ragtest`. Tests never need the network, Qdrant or Ollama.
- Use `t.TempDir()` for files. Never touch the real data folder.
- Name a test for the behavior: `TestFetchMapsItemsToDocuments`. Use a table
  where only the inputs vary.
- Wait on a condition or channel, not on `time.Sleep`.

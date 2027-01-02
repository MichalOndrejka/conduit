# Configuration Reference

Conduit stores its runtime configuration in `config.json` inside its data directory, with the rest of its state (sources, credentials, embedding and sync state, and the Dashboard stats in `stats.jsonl`, kept for 7 days). The data directory is:

| Running | Data directory |
|---------|----------------|
| Locally (`go run`, the binary) on Windows | `%AppData%\Conduit` |
| Locally on macOS | `~/Library/Application Support/Conduit` |
| Locally on Linux | `$XDG_CONFIG_HOME/conduit` (`~/.config/conduit`) |
| In a container | `/data` (the image's volume) |

`CONDUIT_DATA_DIR` overrides the directory, and `CONDUIT_CONFIG` the config file alone. The folder Conduit is started from doesn't matter; the startup log names the config file and data directory in use. The **Settings** page in the web UI edits the embedding, Qdrant, preprocessing and search settings, and the Sources page how many sources sync at once; chunking and `sources_file_path` are set in the file or by env var.

The `localhost` URL defaults below become `host.docker.internal` when Conduit runs in a container (detected via `CONDUIT_IN_CONTAINER`, which the Docker image sets, or `/.dockerenv` / `/run/.containerenv`). Defaults only fill fields absent from `config.json`; saved values and env-var overrides always win.

## Full schema

```json
{
  "embedding": {
    "model": "nomic-embed-text-v2-moe",
    "base_url": "http://localhost:11434/v1",
    "dimensions": 768,
    "max_input_tokens": 512
  },
  "qdrant": {
    "url": "http://localhost:6333",
    "api_key": ""
  },
  "chunking": {
    "max_chunk_size": 2000,
    "overlap": 200
  },
  "preprocessing": {
    "enabled": false,
    "base_url": "http://localhost:11434/v1",
    "model": "",
    "system_prompt": "",
    "source_types": {
      "backlog": true, "requirements": true,
      "commit-history": false, "code": false,
      "test-code": false, "documentation": true
    }
  },
  "search": {
    "pattern_scan_limit": 50000
  },
  "sync": {
    "parallel": 4
  },
  "sources_file_path": "conduit-sources.json"
}
```

---

## Embedding

Conduit talks to any endpoint speaking the OpenAI embeddings API format, such
as [Ollama](https://ollama.ai), for local, private embeddings. There's no
cloud provider option — only local/self-hosted OpenAI-compatible endpoints
are supported.

#### `model`

Model identifier. For Ollama, must match the model name as reported by `ollama list`.

| Recommended model | Dimensions |
|------------------|------------|
| `nomic-embed-text-v2-moe` | `768` |

Pull the model before starting Conduit:

```bash
ollama pull nomic-embed-text-v2-moe
```

#### `base_url`

Base URL for the OpenAI-compatible embeddings endpoint. Default: `http://localhost:11434/v1`.

Change this if Ollama is running on a different host or port. Override with the `EMBEDDING_BASE_URL` env var.

### `dimensions`

Vector dimensions. **Must match the model exactly.** Changing it drops every embedding (see [Changing embedding model](#changing-embedding-model)). Override with `EMBEDDING_DIMENSIONS`.

### `max_input_tokens`

Context window of your embedding model in tokens. Default `512` (matches `nomic-embed-text-v2-moe`; `nomic-embed-text` v1 takes `8192`, `text-embedding-3-small`/`-large` take `8191`). Check your model's card for the correct value. Conduit converts it to a character limit at 2 characters per token, so no chunk exceeds the model's context window. Changing it drops every embedding (see [Changing embedding model](#changing-embedding-model)). Override with `EMBEDDING_MAX_INPUT_TOKENS`.

---

## Qdrant

### `url`

Full Qdrant connection URL, including scheme, e.g. `http://localhost:6333` or
`https://my-cluster.qdrant.io:6333` for Qdrant Cloud. Override with the
`QDRANT_URL` environment variable (useful in Docker where the service name
differs from `localhost`).

### `api_key`

Optional API key sent with every Qdrant request. Required for Qdrant Cloud or
a self-hosted Qdrant with `QDRANT__SERVICE__API_KEY` set. Override with
`QDRANT_API_KEY`.

The Settings page never shows the saved key: leave the field empty to keep it,
or use **Remove key** to delete it. Changing `url` to another server there
needs that server's key.

---

## Chunking

### `max_chunk_size`

Maximum characters per chunk. The chunker splits at sentence boundaries or newlines to stay under this limit. Default `2000`.

### `overlap`

Characters of overlap between consecutive chunks. Overlap preserves context at chunk boundaries. Default `200`. Set to `0` to disable.

Chunking is read at startup. After a change and a restart, each source's next sync re-embeds the documents whose chunks change (see [Incremental sync](sources.md#incremental-sync)); no manual re-index is needed.

---

## Preprocessing (optional LLM summarization)

Runs at sync time, per source type, after fetching and before embedding/indexing.

Each document is first split into chunks using the same chunker and `chunking.overlap` settings used for indexing, and each chunk is summarized independently. This bounds the size of every LLM call to at most `chunking.max_chunk_size` characters regardless of how large the source document is, so a single huge document can't turn into one slow, expensive (or context-window-exceeding) request. The resulting summarized chunks are indexed directly — they are not re-chunked afterward.

### `enabled`

Master switch, toggled on the **Settings** page. Default `false`.

### `base_url` / `model` / `system_prompt`

Chat endpoint, model name, and system prompt used to summarize chunks. `base_url` defaults to `http://localhost:11434/v1` — note the required `/v1` suffix (Ollama's OpenAI-compatible path); the value is used as-is, so a URL without it will fail. `system_prompt` defaults to a built-in technical-summarization prompt if left empty. Override `base_url` with `PREPROCESSING_BASE_URL` and `model` with `PREPROCESSING_MODEL`.

Verifying a local, CPU-only model can be slow — the first request has to load the model into memory before it can reply. The Settings page's Verify button allows up to 2 minutes for preprocessing (vs. 15s for embedding/Qdrant) to accommodate this.

### `source_types`

Map of source type key (`backlog`, `requirements`, `commit-history`, `code`, `test-code`, `documentation`) → whether preprocessing runs for that type. A type absent from the map defaults to enabled. Chunks shorter than 200 characters are always passed through unsummarized.

Like embedding, preprocessing talks to any OpenAI-compatible chat endpoint (e.g. Ollama) — there's no separate cloud provider option.

---

## Search

### `pattern_scan_limit`

How many chunks one `pattern_search` call scans before it stops and reports `"truncated": true` (see [mcp-tools.md](mcp-tools.md#mode-pattern_search--exact-literalregex-match)). Default `50000` — about 90 MB of text at the default chunk size, since only each chunk's text is transferred. Raise it so unfiltered searches cover a large repository; lower it if pattern searches are slow. At most `5000000`. Editable on the **Settings** page; it applies to the next search without a restart.

---

## Sync

### `parallel`

How many sources sync at once, `1` to `8`, default `4`, however each sync was started (**Sync All**, a source's **Sync**, **Save & sync**, `source_sync trigger`); the rest wait as queued. Each running sync also makes that many embedding calls at once, and as many preprocessing calls when preprocessing is on: up to `parallel`² calls reach Ollama at once. Set it with the picker beside **Sync All**; it applies at once, also to queued syncs.

---

## `sources_file_path`

Path to the JSON file where source definitions are persisted. Defaults to `conduit-sources.json`; a relative path is taken inside the data directory.

---

## Environment variables

| Variable | Effect |
|----------|--------|
| `CONDUIT_CONFIG` | Path to `config.json`. Default: `config.json` in the data directory. |
| `CONDUIT_DATA_DIR` | The data directory, holding `config.json`, `conduit-sources.json`, `credentials.enc.json`, `stats.jsonl` and the embedding and sync state. Default: the per-user folder above, or `/data` in a container (the Docker image sets it to `/data`). |
| `CONDUIT_SECRET_KEY` | Base64url Fernet key for encrypting `credentials.enc.json`. Auto-generated and stored as `.secret_key` inside the data directory if not provided. Only needed when the key must live apart from the data directory, e.g. a secret store or several instances sharing one credentials file. Not passed by `docker-compose.yml`. |
| `QDRANT_URL` | Overrides `qdrant.url` in config. |
| `QDRANT_API_KEY` | Overrides `qdrant.api_key`. |
| `EMBEDDING_MODEL` | Overrides `embedding.model`. |
| `EMBEDDING_BASE_URL` | Overrides `embedding.base_url`. |
| `EMBEDDING_DIMENSIONS` | Overrides `embedding.dimensions`. |
| `EMBEDDING_MAX_INPUT_TOKENS` | Overrides `embedding.max_input_tokens`. |
| `PREPROCESSING_MODEL` | Overrides `preprocessing.model`. |
| `PREPROCESSING_BASE_URL` | Overrides `preprocessing.base_url`. |
| `PATTERN_SCAN_LIMIT` | Overrides `search.pattern_scan_limit` — chunks one `pattern_search` call scans. Default: `50000`, at most `5000000`. |
| `CONDUIT_HOST` | Address the HTTP server binds to. Default: `127.0.0.1`, or `0.0.0.0` in a container so the port mapping works. Requests must be addressed to `localhost`, `127.0.0.1`, `::1` or this value, and cross-site browser POSTs are rejected (DNS-rebinding/CSRF protection). |
| `PORT` | HTTP listen port. Default: `8000`. |

Every variable above always overrides the matching `config.json` value on process
start, including on a container restart — if it's set in the environment, a value
saved for the same field from the **Settings** page has no effect until that env
var is unset.

---

## No built-in authentication

Conduit has no login or access control — anyone who can reach the app can
view and change settings, manage credentials and sources, trigger syncs, and
query indexed data via `/mcp`. It's designed to run as a local container
reachable only from `localhost` or a trusted network; don't expose it
directly to the internet.

---

## Changing embedding model

Saving a new `model`, `dimensions`, `max_input_tokens` or `base_url` in
Settings asks for confirmation, then:

1. Drops every Qdrant collection, experience memories included, and
   re-creates them empty at the new dimension.
2. Marks every source `needs-reindex`.

Re-sync every source afterwards. If Qdrant can't be reached, Settings says
so and the next save or start retries the drop.

A new model, dimensions or max input tokens set outside Settings
(`EMBEDDING_*` env vars, an edited `config.json`) is caught at the next start
and handled the same way, with a `WARNING` in the log. A new base URL alone
keeps the embeddings there, as the same model serves them.

---

## Credential key

Credentials are encrypted with a key auto-generated as `.secret_key` in the
data directory, next to the credentials, so both survive restarts and
updates together. To keep the key elsewhere (a secret store, or several
instances sharing one credentials file), set `CONDUIT_SECRET_KEY`:

```bash
openssl rand -base64 32 | tr '+/' '-_'
```

Docker volumes and other install options: see [Customization](customization.md).

---

## Credential library

Secrets (PATs, tokens, API keys) are managed on the **`/credentials`** page in the web UI, not as environment variables. Each credential has a name; the secret value is Fernet-encrypted before being written to disk.

Source config fields (`Pat`, `Token`, `Password`, `ApiKeyValue`) store the credential name. At sync time, Conduit looks up the name in the in-memory cache, decrypts the value, and passes it to the HTTP client — the plaintext secret never appears in `conduit-sources.json` or the config file.

**Cross-system portability**: credential names are stable identifiers. When you export sources and import them on another machine, the `/credentials` page shows one warning per referenced-but-missing credential, with a **Create** button that opens the add form with that name filled in, so you can create them before syncing. An export holds each source's id, type, name, disabled flag and config only — no sync times, status or errors — so imported sources show as never synced until you sync them here. Import is strict: every source must have a current type, a `Provider` of `api` or `github`, only that provider's config keys, and a config the source form would accept, and the file may hold no other fields (the sync fields older exports carry are dropped). If any source fails, nothing is imported and the error names each bad source. Test Cases and Work Items sources from older exports must be changed to Requirement or Backlog first.

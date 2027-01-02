// Package config is the Go port of app/config.py: JSON config file with
// env-var overrides for Docker/cloud deploys.
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
)

type EmbeddingConfig struct {
	Model          string `json:"model"`
	BaseURL        string `json:"base_url"`
	Dimensions     int    `json:"dimensions"`
	MaxInputTokens int    `json:"max_input_tokens"` // embedding model's context window in tokens
}

type QdrantConfig struct {
	URL    string `json:"url"`
	APIKey string `json:"api_key"`
}

type ChunkingConfig struct {
	MaxChunkSize int `json:"max_chunk_size"`
	Overlap      int `json:"overlap"`
}

type PreprocessingConfig struct {
	Enabled      bool            `json:"enabled"`
	BaseURL      string          `json:"base_url"`
	Model        string          `json:"model"`
	SystemPrompt string          `json:"system_prompt"`
	SourceTypes  map[string]bool `json:"source_types"`
}

// SearchConfig tunes the search tools.
type SearchConfig struct {
	// PatternScanLimit caps how many chunks one pattern_search call scans.
	PatternScanLimit int `json:"pattern_scan_limit"`
}

// SyncConfig tunes syncing.
type SyncConfig struct {
	// Parallel is how many sources sync at once, MinSyncParallel to
	// MaxSyncParallel, and how many embedding (and preprocessing) calls each
	// running sync makes at once: Parallel² calls in flight at most.
	Parallel int `json:"parallel"`
}

// RequestsPerSync is how many embedding or preprocessing calls one sync
// makes at once: the Sync All picker's value, as SyncConfig.Parallel says.
func (c *AppConfig) RequestsPerSync() int { return ClampSyncParallel(c.Snapshot().Sync.Parallel) }

// Bounds and default of SyncConfig.Parallel.
const (
	MinSyncParallel     = 1
	MaxSyncParallel     = 8
	DefaultSyncParallel = 4
)

// ClampSyncParallel brings n within MinSyncParallel…MaxSyncParallel; 0 (not
// set) is DefaultSyncParallel.
func ClampSyncParallel(n int) int {
	if n == 0 {
		return DefaultSyncParallel
	}
	return min(max(n, MinSyncParallel), MaxSyncParallel)
}

// AppConfig is every setting. The running services share one *AppConfig, which
// the Settings page changes while they work: read it with Snapshot and change
// it with Update. Only startup, before anything runs, uses the fields directly.
type AppConfig struct {
	Embedding       EmbeddingConfig     `json:"embedding"`
	Qdrant          QdrantConfig        `json:"qdrant"`
	Chunking        ChunkingConfig      `json:"chunking"`
	Preprocessing   PreprocessingConfig `json:"preprocessing"`
	Search          SearchConfig        `json:"search"`
	Sync            SyncConfig          `json:"sync"`
	SourcesFilePath string              `json:"sources_file_path"`
}

// valuesMu guards the fields of every AppConfig, and updateMu keeps updates
// from overwriting each other. They are package variables because a process
// has one config, and a lock inside the struct would forbid copying it.
var valuesMu, updateMu sync.Mutex

// Snapshot returns a copy of the current settings that later updates don't
// touch. Values that belong together, such as a URL and its key, must come
// from one snapshot. Its maps are shared: don't change them.
func (c *AppConfig) Snapshot() *AppConfig {
	valuesMu.Lock()
	defer valuesMu.Unlock()
	snap := *c
	return &snap
}

// Update applies change to a copy of the settings, saves that to the config
// file, and only then puts it in use, so settings that couldn't be saved are
// never half applied. change must replace maps, not modify them.
func (c *AppConfig) Update(change func(*AppConfig)) error {
	updateMu.Lock()
	defer updateMu.Unlock()
	next := c.Snapshot()
	change(next)
	if err := Save(next); err != nil {
		return err
	}
	valuesMu.Lock()
	defer valuesMu.Unlock()
	*c = *next
	return nil
}

// InContainer reports whether Conduit is running inside a container. The
// Dockerfile sets CONDUIT_IN_CONTAINER=1; the marker files cover images built
// elsewhere (/.dockerenv for Docker, /run/.containerenv for Podman).
func InContainer() bool {
	if v := os.Getenv("CONDUIT_IN_CONTAINER"); v != "" {
		b, err := strconv.ParseBool(v)
		return err == nil && b
	}
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// defaultHost is where Qdrant/Ollama are assumed to run on first start:
// the host machine. Inside a container localhost is the container itself,
// so point at the host via Docker's host.docker.internal alias instead.
func defaultHost() string {
	if InContainer() {
		return "host.docker.internal"
	}
	return "localhost"
}

func defaults() AppConfig {
	host := defaultHost()
	return AppConfig{
		Embedding: EmbeddingConfig{
			Model:          "nomic-embed-text-v2-moe",
			BaseURL:        "http://" + host + ":11434/v1",
			Dimensions:     768,
			MaxInputTokens: 512,
		},
		Qdrant:   QdrantConfig{URL: "http://" + host + ":6333"},
		Chunking: ChunkingConfig{MaxChunkSize: 2000, Overlap: 200},
		Preprocessing: PreprocessingConfig{
			BaseURL: "http://" + host + ":11434/v1",
			SourceTypes: map[string]bool{
				"backlog": true, "requirements": true,
				"commit-history": false, "pipeline-run": false, "pull-request": false, "code": false,
				"test-code": false, "documentation": true,
			},
		},
		Search:          SearchConfig{PatternScanLimit: DefaultPatternScanLimit},
		Sync:            SyncConfig{Parallel: DefaultSyncParallel},
		SourcesFilePath: "conduit-sources.json",
	}
}

// dataDir is where Conduit keeps its state (config.json, sources,
// credentials, embedding and sync state): CONDUIT_DATA_DIR when set, /data
// in a container (the image's volume), otherwise the per-user app folder —
// %AppData%\Conduit on Windows, ~/Library/Application Support/Conduit on
// macOS, $XDG_CONFIG_HOME/conduit (~/.config/conduit) on Linux — so state
// never depends on the directory Conduit was started from.
func dataDir() string {
	if d := os.Getenv("CONDUIT_DATA_DIR"); d != "" {
		return d
	}
	if InContainer() {
		return "/data"
	}
	if d, err := os.UserConfigDir(); err == nil && d != "" {
		name := "Conduit"
		if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
			name = "conduit"
		}
		return filepath.Join(d, name)
	}
	return "."
}

func configPath() string {
	if p := os.Getenv("CONDUIT_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(dataDir(), "config.json")
}

// Load reads config.json (if present) and applies env-var overrides,
// mirroring app/config.py:load_config.
func Load() (*AppConfig, error) {
	cfg := defaults()
	if data, err := os.ReadFile(configPath()); err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, err
		}
	}

	if v := os.Getenv("QDRANT_URL"); v != "" {
		cfg.Qdrant.URL = v
	}
	if v := os.Getenv("QDRANT_API_KEY"); v != "" {
		cfg.Qdrant.APIKey = v
	}
	if v := os.Getenv("EMBEDDING_MODEL"); v != "" {
		cfg.Embedding.Model = v
	}
	if v := os.Getenv("EMBEDDING_BASE_URL"); v != "" {
		cfg.Embedding.BaseURL = v
	}
	if v := os.Getenv("EMBEDDING_DIMENSIONS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Embedding.Dimensions = n
		}
	}
	if v := os.Getenv("EMBEDDING_MAX_INPUT_TOKENS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Embedding.MaxInputTokens = n
		}
	}
	if v := os.Getenv("PREPROCESSING_MODEL"); v != "" {
		cfg.Preprocessing.Model = v
	}
	if v := os.Getenv("PREPROCESSING_BASE_URL"); v != "" {
		cfg.Preprocessing.BaseURL = v
	}
	if v := os.Getenv("PATTERN_SCAN_LIMIT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Search.PatternScanLimit = min(n, MaxPatternScanLimit)
		}
	}
	dir := dataDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(cfg.SourcesFilePath) {
		cfg.SourcesFilePath = filepath.Join(dir, filepath.Base(cfg.SourcesFilePath))
	}
	return &cfg, nil
}

// DataDir returns the directory holding sources/credentials/config state.
func DataDir(cfg *AppConfig) string {
	return filepath.Dir(cfg.Snapshot().SourcesFilePath)
}

// Path returns the resolved config file path, for display on the Settings page.
func Path() string {
	return configPath()
}

// Save persists cfg to the config file as JSON, mirroring save_config in
// app/config.py. To change the settings in use, call Update.
func Save(cfg *AppConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	path := configPath()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		// path may be a bind-mounted single file (its own mount point), which
		// forbids renaming over it (EBUSY) — fall back to an in-place write.
		_ = os.Remove(tmp)
		return os.WriteFile(path, data, 0o644)
	}
	return nil
}

// DefaultPatternScanLimit is how many chunks one pattern_search call scans
// when the config doesn't say: about 90 MB of text at the default chunk size.
const DefaultPatternScanLimit = 50000

// MaxPatternScanLimit bounds the setting, so one tool call can't be made to
// pull an unbounded amount of text out of Qdrant.
const MaxPatternScanLimit = 5_000_000

// PatternScanLimit is the effective pattern_search scan limit: the
// configured value capped at MaxPatternScanLimit, or the default when unset.
func (c *AppConfig) PatternScanLimit() int {
	if c == nil {
		return DefaultPatternScanLimit
	}
	limit := c.Snapshot().Search.PatternScanLimit
	if limit <= 0 {
		return DefaultPatternScanLimit
	}
	return min(limit, MaxPatternScanLimit)
}

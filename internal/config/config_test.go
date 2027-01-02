package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// useConfigFile points CONDUIT_CONFIG and CONDUIT_DATA_DIR at a fresh
// t.TempDir() (config.json nonexistent by default), isolating each test from
// the real per-user data folder and from any other test's env var state.
func useConfigFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	t.Setenv("CONDUIT_CONFIG", path)
	t.Setenv("CONDUIT_DATA_DIR", dir)
	// Pin host detection so localhost defaults hold even when the tests
	// themselves run inside a container (e.g. CI).
	t.Setenv("CONDUIT_IN_CONTAINER", "0")
	return path
}

func TestLoadDefaultsInContainerPointAtDockerHost(t *testing.T) {
	useConfigFile(t)
	t.Setenv("CONDUIT_IN_CONTAINER", "1")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Qdrant.URL != "http://host.docker.internal:6333" {
		t.Errorf("Qdrant.URL = %q, want host.docker.internal default", cfg.Qdrant.URL)
	}
	if cfg.Embedding.BaseURL != "http://host.docker.internal:11434/v1" {
		t.Errorf("Embedding.BaseURL = %q, want host.docker.internal default", cfg.Embedding.BaseURL)
	}
	if cfg.Preprocessing.BaseURL != "http://host.docker.internal:11434/v1" {
		t.Errorf("Preprocessing.BaseURL = %q, want host.docker.internal default", cfg.Preprocessing.BaseURL)
	}
}

func TestLoadInContainerKeepsSavedURLs(t *testing.T) {
	path := useConfigFile(t)
	t.Setenv("CONDUIT_IN_CONTAINER", "1")
	if err := os.WriteFile(path, []byte(`{"qdrant":{"url":"http://qdrant:6333"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Qdrant.URL != "http://qdrant:6333" {
		t.Errorf("Qdrant.URL = %q, want saved value to win over container default", cfg.Qdrant.URL)
	}
}

func TestLoadDefaultsWhenNoConfigFile(t *testing.T) {
	path := useConfigFile(t)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Embedding.Model != "nomic-embed-text-v2-moe" {
		t.Errorf("Embedding.Model = %q, want default", cfg.Embedding.Model)
	}
	if cfg.Sync.Parallel != 4 || cfg.RequestsPerSync() != 4 {
		t.Errorf("Sync.Parallel = %d, RequestsPerSync = %d; want 4", cfg.Sync.Parallel, cfg.RequestsPerSync())
	}
	if cfg.Qdrant.URL != "http://localhost:6333" {
		t.Errorf("Qdrant.URL = %q, want default http://localhost:6333", cfg.Qdrant.URL)
	}
	if cfg.Chunking.MaxChunkSize != 2000 || cfg.Chunking.Overlap != 200 {
		t.Errorf("Chunking = %+v, want default 2000/200", cfg.Chunking)
	}
	if want := filepath.Join(filepath.Dir(path), "conduit-sources.json"); cfg.SourcesFilePath != want {
		t.Errorf("SourcesFilePath = %q, want %q", cfg.SourcesFilePath, want)
	}
	if !cfg.Preprocessing.SourceTypes["backlog"] || cfg.Preprocessing.SourceTypes["code"] {
		t.Errorf("Preprocessing.SourceTypes = %+v, want default preset", cfg.Preprocessing.SourceTypes)
	}
}

func TestLoadPartialConfigFileKeepsRemainingDefaults(t *testing.T) {
	path := useConfigFile(t)
	if err := os.WriteFile(path, []byte(`{"embedding":{"model":"custom-model"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Embedding.Model != "custom-model" {
		t.Errorf("Embedding.Model = %q, want %q from config file", cfg.Embedding.Model, "custom-model")
	}
	// Fields absent from the JSON must keep the struct's pre-unmarshal
	// (default) value rather than being zeroed out.
	if cfg.Embedding.MaxInputTokens != 512 {
		t.Errorf("Embedding.MaxInputTokens = %d, want default 512 preserved", cfg.Embedding.MaxInputTokens)
	}
	if cfg.Qdrant.URL != "http://localhost:6333" {
		t.Errorf("Qdrant.URL = %q, want default preserved", cfg.Qdrant.URL)
	}
}

func TestLoadInvalidJSONErrors(t *testing.T) {
	path := useConfigFile(t)
	if err := os.WriteFile(path, []byte(`{not valid json`), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(); err == nil {
		t.Fatal("expected error for malformed config.json, got nil")
	}
}

func TestLoadEnvVarOverrides(t *testing.T) {
	useConfigFile(t)

	t.Setenv("QDRANT_URL", "https://qdrant.internal:7000")
	t.Setenv("QDRANT_API_KEY", "qd-key")
	t.Setenv("EMBEDDING_MODEL", "env-model")
	t.Setenv("EMBEDDING_BASE_URL", "http://env-embed/v1")
	t.Setenv("EMBEDDING_DIMENSIONS", "1536")
	t.Setenv("EMBEDDING_MAX_INPUT_TOKENS", "4096")
	t.Setenv("PREPROCESSING_MODEL", "env-chat-model")
	t.Setenv("PREPROCESSING_BASE_URL", "http://env-chat/v1")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"Qdrant.URL", cfg.Qdrant.URL, "https://qdrant.internal:7000"},
		{"Qdrant.APIKey", cfg.Qdrant.APIKey, "qd-key"},
		{"Embedding.Model", cfg.Embedding.Model, "env-model"},
		{"Embedding.BaseURL", cfg.Embedding.BaseURL, "http://env-embed/v1"},
		{"Embedding.Dimensions", cfg.Embedding.Dimensions, 1536},
		{"Embedding.MaxInputTokens", cfg.Embedding.MaxInputTokens, 4096},
		{"Preprocessing.Model", cfg.Preprocessing.Model, "env-chat-model"},
		{"Preprocessing.BaseURL", cfg.Preprocessing.BaseURL, "http://env-chat/v1"},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestLoadInvalidIntEnvVarIgnored(t *testing.T) {
	useConfigFile(t)
	t.Setenv("EMBEDDING_DIMENSIONS", "not-a-number")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Embedding.Dimensions != 768 {
		t.Errorf("Embedding.Dimensions = %d, want default 768 preserved when env var is unparsable", cfg.Embedding.Dimensions)
	}
}

func TestLoadDataDirCreatesAndRelocatesRelativeSourcesPath(t *testing.T) {
	useConfigFile(t)
	dataDir := filepath.Join(t.TempDir(), "nested", "data")
	t.Setenv("CONDUIT_DATA_DIR", dataDir)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dataDir); err != nil {
		t.Fatalf("CONDUIT_DATA_DIR was not created: %v", err)
	}
	want := filepath.Join(dataDir, "conduit-sources.json")
	if cfg.SourcesFilePath != want {
		t.Errorf("SourcesFilePath = %q, want %q", cfg.SourcesFilePath, want)
	}
}

func TestLoadDataDirDoesNotOverrideAbsoluteSourcesPath(t *testing.T) {
	path := useConfigFile(t)
	absPath := filepath.Join(t.TempDir(), "elsewhere", "my-sources.json")
	encoded, err := json.Marshal(absPath)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"sources_file_path":` + string(encoded) + `}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONDUIT_DATA_DIR", filepath.Join(t.TempDir(), "data"))

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SourcesFilePath != absPath {
		t.Errorf("SourcesFilePath = %q, want unchanged absolute path %q", cfg.SourcesFilePath, absPath)
	}
}

func TestDataDirHelper(t *testing.T) {
	cfg := &AppConfig{SourcesFilePath: filepath.Join("some", "dir", "conduit-sources.json")}
	if got, want := DataDir(cfg), filepath.Join("some", "dir"); got != want {
		t.Errorf("DataDir() = %q, want %q", got, want)
	}
}

func TestPathReflectsConduitConfigEnvVar(t *testing.T) {
	path := useConfigFile(t)
	if got := Path(); got != path {
		t.Errorf("Path() = %q, want %q", got, path)
	}
}

func TestPathDefaultsToPerUserFolderWhenRunLocally(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", "")
	t.Setenv("CONDUIT_DATA_DIR", "")
	t.Setenv("CONDUIT_IN_CONTAINER", "0")
	base, err := os.UserConfigDir()
	if err != nil {
		t.Skipf("no per-user config folder here: %v", err)
	}
	got := Path()
	if filepath.Dir(filepath.Dir(got)) != base || filepath.Base(got) != "config.json" {
		t.Errorf("Path() = %q, want config.json in a Conduit folder under %q", got, base)
	}
	if name := filepath.Base(filepath.Dir(got)); name != "Conduit" && name != "conduit" {
		t.Errorf("Path() = %q, want it in a Conduit folder", got)
	}
}

func TestPathDefaultsToDataVolumeInContainer(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", "")
	t.Setenv("CONDUIT_DATA_DIR", "")
	t.Setenv("CONDUIT_IN_CONTAINER", "1")
	if got, want := Path(), filepath.Join("/data", "config.json"); got != want {
		t.Errorf("Path() = %q, want %q", got, want)
	}
}

func TestPathUsesDataDirWhenConfigEnvUnset(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", "")
	dataDir := t.TempDir()
	t.Setenv("CONDUIT_DATA_DIR", dataDir)

	want := filepath.Join(dataDir, "config.json")
	if got := Path(); got != want {
		t.Errorf("Path() = %q, want %q", got, want)
	}
}

func TestSaveThenLoadRoundTripsUnderDataDirOnly(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", "")
	dataDir := t.TempDir()
	t.Setenv("CONDUIT_DATA_DIR", dataDir)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Embedding.Model = "data-dir-round-trip-model"

	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "config.json")); err != nil {
		t.Fatalf("config.json was not written under CONDUIT_DATA_DIR: %v", err)
	}

	reloaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Embedding.Model != "data-dir-round-trip-model" {
		t.Errorf("Embedding.Model = %q after round-trip, want %q", reloaded.Embedding.Model, "data-dir-round-trip-model")
	}
}

func TestSaveThenLoadRoundTrips(t *testing.T) {
	useConfigFile(t)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Embedding.Model = "round-trip-model"
	cfg.Sync.Parallel = 7
	cfg.Qdrant.URL = "http://round-trip-host:6333"

	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Embedding.Model != "round-trip-model" {
		t.Errorf("Embedding.Model = %q after round-trip, want %q", reloaded.Embedding.Model, "round-trip-model")
	}
	if reloaded.Sync.Parallel != 7 {
		t.Errorf("Sync.Parallel = %d after round-trip, want 7", reloaded.Sync.Parallel)
	}
	if reloaded.Qdrant.URL != "http://round-trip-host:6333" {
		t.Errorf("Qdrant.URL = %q after round-trip, want %q", reloaded.Qdrant.URL, "http://round-trip-host:6333")
	}
}

func TestSaveOverwritesExistingFile(t *testing.T) {
	path := useConfigFile(t)
	if err := os.WriteFile(path, []byte(`{"embedding":{"model":"old-model"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Embedding.Model != "old-model" {
		t.Fatalf("precondition failed: Embedding.Model = %q", cfg.Embedding.Model)
	}
	cfg.Embedding.Model = "new-model"
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Embedding.Model != "new-model" {
		t.Errorf("Embedding.Model = %q after Save, want %q", reloaded.Embedding.Model, "new-model")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("expected .tmp file to be renamed away, got stat err = %v", err)
	}
}

func TestPatternScanLimitDefaultsSettingAndEnv(t *testing.T) {
	path := useConfigFile(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PatternScanLimit() != DefaultPatternScanLimit {
		t.Errorf("default = %d, want %d", cfg.PatternScanLimit(), DefaultPatternScanLimit)
	}

	// A config file written before the setting existed keeps the default.
	if err := os.WriteFile(path, []byte(`{"search":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = Load(); cfg.PatternScanLimit() != DefaultPatternScanLimit {
		t.Errorf("unset in file = %d, want the default", cfg.PatternScanLimit())
	}

	if err := os.WriteFile(path, []byte(`{"search":{"pattern_scan_limit":120000}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = Load(); cfg.PatternScanLimit() != 120000 {
		t.Errorf("from file = %d, want 120000", cfg.PatternScanLimit())
	}

	t.Setenv("PATTERN_SCAN_LIMIT", "999999999")
	if cfg, _ = Load(); cfg.PatternScanLimit() != MaxPatternScanLimit {
		t.Errorf("env over the max = %d, want %d", cfg.PatternScanLimit(), MaxPatternScanLimit)
	}
	if (*AppConfig)(nil).PatternScanLimit() != DefaultPatternScanLimit {
		t.Error("a nil config must give the default")
	}
}

func TestInContainerEnvOverridesMarkerFiles(t *testing.T) {
	for _, tc := range []struct {
		val  string
		want bool
	}{{"1", true}, {"true", true}, {"0", false}, {"false", false}, {"banana", false}} {
		t.Setenv("CONDUIT_IN_CONTAINER", tc.val)
		if got := InContainer(); got != tc.want {
			t.Errorf("CONDUIT_IN_CONTAINER=%q: InContainer() = %v, want %v", tc.val, got, tc.want)
		}
	}
}

func TestDataDirFallsBackToCurrentFolderWithoutUserConfigDir(t *testing.T) {
	t.Setenv("CONDUIT_DATA_DIR", "")
	t.Setenv("CONDUIT_IN_CONTAINER", "0")
	// os.UserConfigDir reads these per platform; with all unset it fails.
	t.Setenv("APPDATA", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "")
	if got := dataDir(); got != "." {
		t.Errorf("dataDir() = %q, want \".\"", got)
	}
}

func TestSaveFailsWhenConfigFolderIsMissing(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", filepath.Join(t.TempDir(), "missing", "config.json"))
	if err := Save(&AppConfig{}); err == nil {
		t.Error("expected an error saving into a missing folder")
	}
}

func TestSaveFailsWhenConfigPathIsADirectory(t *testing.T) {
	// The rename over a directory fails and so does the in-place fallback.
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONDUIT_CONFIG", path)
	if err := Save(&AppConfig{}); err == nil {
		t.Error("expected an error")
	}
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Error("temp file left behind")
	}
}

func TestClampSyncParallel(t *testing.T) {
	for in, want := range map[int]int{0: DefaultSyncParallel, -3: MinSyncParallel, 1: 1, 6: 6, 50: MaxSyncParallel} {
		if got := ClampSyncParallel(in); got != want {
			t.Errorf("ClampSyncParallel(%d) = %d, want %d", in, got, want)
		}
	}
}

// The Sync All picker's value is also each sync's embedding and
// preprocessing calls at once, within the picker's bounds.
func TestRequestsPerSyncFollowsThePicker(t *testing.T) {
	for parallel, want := range map[int]int{0: DefaultSyncParallel, 1: 1, 6: 6, 99: MaxSyncParallel} {
		cfg := &AppConfig{Sync: SyncConfig{Parallel: parallel}}
		if got := cfg.RequestsPerSync(); got != want {
			t.Errorf("RequestsPerSync with parallel %d = %d, want %d", parallel, got, want)
		}
	}
}

func TestUpdateSavesThenAppliesAndSnapshotsStay(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	cfg := &AppConfig{Qdrant: QdrantConfig{URL: "http://old", APIKey: "k"}}
	before := cfg.Snapshot()
	if err := cfg.Update(func(c *AppConfig) { c.Qdrant = QdrantConfig{URL: "http://new"} }); err != nil {
		t.Fatal(err)
	}
	if before.Qdrant.URL != "http://old" || before.Qdrant.APIKey != "k" {
		t.Errorf("an earlier snapshot changed: %+v", before.Qdrant)
	}
	if got := cfg.Snapshot().Qdrant; got != (QdrantConfig{URL: "http://new"}) {
		t.Errorf("settings in use = %+v", got)
	}
	if data, err := os.ReadFile(Path()); err != nil || !strings.Contains(string(data), "http://new") {
		t.Errorf("config.json = %s, err %v", data, err)
	}
}

func TestUpdateThatCannotBeSavedChangesNothing(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", filepath.Join(t.TempDir(), "missing", "config.json"))
	cfg := &AppConfig{Qdrant: QdrantConfig{URL: "http://old"}}
	if err := cfg.Update(func(c *AppConfig) { c.Qdrant.URL = "http://new" }); err == nil {
		t.Fatal("expected the failed write to be reported")
	}
	if cfg.Qdrant.URL != "http://old" {
		t.Errorf("URL = %q, want it unchanged", cfg.Qdrant.URL)
	}
}

func TestConcurrentUpdatesKeepEachOthersChanges(t *testing.T) {
	t.Setenv("CONDUIT_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	cfg := &AppConfig{}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := cfg.Update(func(c *AppConfig) { c.Chunking.Overlap++ }); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if cfg.Chunking.Overlap != 20 {
		t.Errorf("Overlap = %d, want 20", cfg.Chunking.Overlap)
	}
}

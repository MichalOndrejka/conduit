// Package embedstate records which embedding settings built the indexed
// vectors, so a change made outside the Settings page (an env var such as
// EMBEDDING_MODEL in docker-compose, or a hand-edited config.json) is caught
// at startup instead of silently mixing vectors built two ways in one
// collection.
package embedstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/store"
)

const fileName = "embedding-state.json"

// State is the part of the embedding config that determines what the
// vectors are: the model, its dimensions, and the max input tokens, which
// decide how text is chunked and truncated before it is embedded. BaseURL is
// deliberately excluded: moving Ollama to another host serves the same model
// and keeps existing vectors valid.
type State struct {
	Model      string `json:"model"`
	Dimensions int    `json:"dimensions"`
	// MaxInputTokens is 0 in a state recorded before it was tracked.
	MaxInputTokens int `json:"max_input_tokens,omitempty"`
}

func stateOf(ec config.EmbeddingConfig) State {
	return State{Model: ec.Model, Dimensions: ec.Dimensions, MaxInputTokens: ec.MaxInputTokens}
}

// Differs reports whether vectors built under s are out of date for ec, so
// every embedding must be dropped. A state recorded before MaxInputTokens
// was tracked is compared on model and dimensions only: the limit it was
// built with is unknown, and the sync fingerprint re-embeds each source
// anyway if it changed.
func (s State) Differs(ec config.EmbeddingConfig) bool {
	cur := stateOf(ec)
	if s.MaxInputTokens == 0 {
		cur.MaxInputTokens = 0
	}
	return s != cur
}

// Load returns the recorded state; ok is false if none was recorded yet.
func Load(dataDir string) (st State, ok bool, err error) {
	data, err := os.ReadFile(filepath.Join(dataDir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, false, fmt.Errorf("%s: %w", fileName, err)
	}
	return st, true, nil
}

// Save records ec as the config the current vectors were built with.
func Save(dataDir string, ec config.EmbeddingConfig) error {
	data, err := json.MarshalIndent(stateOf(ec), "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, fileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DropAll deletes every collection, recreates them empty at the new size so
// tools never see one missing, and flags all sources for reindex — what a
// vector-incompatible embedding change requires.
func DropAll(ctx context.Context, vectors *rag.VectorStore, sources *store.SourceConfigStore, dimensions int) error {
	existing, err := vectors.ListCollections(ctx)
	if err != nil {
		// Nothing dropped, but the sources are still flagged.
		return errors.Join(err, sources.ResetAllSyncStatus("needs-reindex"))
	}
	var errs []error
	for _, name := range existing {
		for _, col := range models.AllCollections {
			if name == col {
				errs = append(errs, vectors.DeleteCollection(ctx, col))
			}
		}
	}
	errs = append(errs,
		vectors.EnsureCollections(ctx, models.AllCollections, dimensions),
		sources.ResetAllSyncStatus("needs-reindex"),
	)
	return errors.Join(errs...)
}

// Reconcile compares the configured embedding model, dimensions and max
// input tokens with the ones recorded in dataDir. On a change it drops all
// collections (including experience memories, which were embedded the old
// way) and flags sources for reindex, then records the new state. On first
// run it only records the state; a state recorded before max input tokens
// was tracked gets it added without a drop. changed reports whether a drop
// happened.
//
// If the drop fails (e.g. Qdrant unreachable), the old state is kept so the
// next start retries; sources are still flagged so the UI shows they need
// reindexing.
func Reconcile(ctx context.Context, dataDir string, ec config.EmbeddingConfig, vectors *rag.VectorStore, sources *store.SourceConfigStore) (changed bool, prev State, err error) {
	prev, ok, err := Load(dataDir)
	if err != nil {
		return false, prev, err
	}
	if !ok {
		return false, prev, Save(dataDir, ec)
	}
	if !prev.Differs(ec) {
		if prev != stateOf(ec) {
			return false, prev, Save(dataDir, ec)
		}
		return false, prev, nil
	}
	if err := DropAll(ctx, vectors, sources, ec.Dimensions); err != nil {
		_ = sources.ResetAllSyncStatus("needs-reindex")
		return true, prev, fmt.Errorf("dropping collections: %w", err)
	}
	return true, prev, Save(dataDir, ec)
}

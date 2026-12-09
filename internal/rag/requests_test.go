package rag

import (
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
)

// A change of the Sync All picker changes how many embedding and
// preprocessing calls a sync makes, without a restart.
func TestRequestsPerSyncFollowThePickerLive(t *testing.T) {
	cfg := &config.AppConfig{Sync: config.SyncConfig{Parallel: 2}}
	embed := NewEmbeddingService(cfg)
	if got := embed.concurrency(); got != 2 {
		t.Fatalf("embedding calls at once = %d, want 2", got)
	}
	cfg.Sync.Parallel = 6
	if got := embed.concurrency(); got != 6 {
		t.Errorf("after the picker changed to 6: embedding calls at once = %d", got)
	}
	if got := NewDocumentPreprocessor(cfg).concurrency; got != 6 {
		t.Errorf("preprocessing calls at once = %d, want 6", got)
	}
}

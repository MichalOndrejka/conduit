package rag

import (
	"fmt"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
)

func chunkerWith(maxSize, overlap int) *TextChunker {
	cfg := &config.AppConfig{}
	cfg.Chunking.MaxChunkSize = maxSize
	cfg.Chunking.Overlap = overlap
	cfg.Embedding.MaxInputTokens = 8192
	return NewTextChunker(cfg)
}

func TestEmptyText(t *testing.T) {
	if got := chunkerWith(100, 10).Chunk(""); len(got) != 0 {
		t.Errorf("expected no chunks, got %d", len(got))
	}
}

func TestSingleChunkFastPath(t *testing.T) {
	chunks := chunkerWith(100, 10).Chunk("short text")
	if len(chunks) != 1 || chunks[0].Text != "short text" {
		t.Errorf("unexpected chunks: %+v", chunks)
	}
}

func TestNeverExceedsMaxSize(t *testing.T) {
	text := strings.Repeat("x", 5000) // no sentence breaks, no newlines
	for _, c := range chunkerWith(200, 20).Chunk(text) {
		if len(c.Text) > 200 {
			t.Errorf("chunk of %d chars exceeds max 200", len(c.Text))
		}
	}
}

func TestBreaksAtSentenceBoundary(t *testing.T) {
	text := strings.Repeat("This is a sentence. ", 50)
	for _, c := range chunkerWith(100, 10).Chunk(text) {
		if !strings.HasSuffix(c.Text, ".") {
			t.Errorf("chunk does not end at a sentence boundary: %q", c.Text)
		}
	}
}

func TestBreaksAtNewlineForCode(t *testing.T) {
	var b strings.Builder
	for range 60 {
		b.WriteString("func doSomething(arg int) int { return arg }\n")
	}
	for _, c := range chunkerWith(200, 20).Chunk(b.String()) {
		if strings.Contains(c.Text, "{ ret\nurn") {
			t.Errorf("line split mid-statement: %q", c.Text)
		}
		if len(c.Text) > 200 {
			t.Errorf("chunk exceeds max size: %d", len(c.Text))
		}
	}
}

func TestClampsToEmbeddingLimit(t *testing.T) {
	cfg := &config.AppConfig{}
	cfg.Chunking.MaxChunkSize = 100000
	cfg.Chunking.Overlap = 10
	cfg.Embedding.MaxInputTokens = 100 // 100 tokens × 2 chars = 200 chars
	c := NewTextChunker(cfg)
	for _, ch := range c.Chunk(strings.Repeat("y", 1000)) {
		if len(ch.Text) > 200 {
			t.Errorf("chunk of %d chars exceeds clamped limit 200", len(ch.Text))
		}
	}
}

// Lowering Max input tokens on the Settings page shrinks the chunks of the
// next sync without a restart, so Embed never has to cut a chunk short.
func TestChunkSizeFollowsALiveMaxInputTokensChange(t *testing.T) {
	cfg := &config.AppConfig{}
	cfg.Chunking.MaxChunkSize = 2000
	cfg.Chunking.Overlap = 10
	cfg.Embedding.MaxInputTokens = 8192
	c := NewTextChunker(cfg)
	if got := c.maxSize(); got != 2000 {
		t.Fatalf("maxSize under the limit = %d, want 2000", got)
	}

	cfg.Embedding.MaxInputTokens = 512 // 1024 chars
	for _, ch := range c.Chunk(strings.Repeat("y", 5000)) {
		if len(ch.Text) > 1024 {
			t.Fatalf("chunk of %d chars after lowering the limit, want ≤ 1024", len(ch.Text))
		}
	}
	c.maxSize() // the same limit again: no second warning
	if c.warnedLimit != 1024 {
		t.Errorf("warnedLimit = %d, want 1024", c.warnedLimit)
	}
}

func TestChunkIndicesAreSequential(t *testing.T) {
	chunks := chunkerWith(100, 10).Chunk(strings.Repeat("Word after word. ", 100))
	for i, c := range chunks {
		if c.Index != i {
			t.Errorf("chunk %d has index %d", i, c.Index)
		}
	}
}

func TestChunkDocumentPrefixesHeaderAndStaysWithinMaxSize(t *testing.T) {
	c := chunkerWith(300, 20)
	doc := &models.SourceDocument{Text: strings.Repeat("log line without breaks ", 100), ChunkHeader: "Run #7 > Build > Job > Test"}
	chunks := WithChunkHeaders(doc.ChunkHeader, c.ChunkDocument(doc))
	if len(chunks) < 2 {
		t.Fatalf("expected several chunks, got %d", len(chunks))
	}
	for i, ch := range chunks {
		want := fmt.Sprintf("[Run #7 > Build > Job > Test | chunk %d/%d]\n", i+1, len(chunks))
		if !strings.HasPrefix(ch.Text, want) {
			t.Errorf("chunk %d does not start with %q: %q", i, want, ch.Text[:min(len(ch.Text), 60)])
		}
		if len(ch.Text) > 300 {
			t.Errorf("chunk %d is %d chars including its header, exceeds max 300", i, len(ch.Text))
		}
		if ch.Index != i {
			t.Errorf("chunk %d has index %d", i, ch.Index)
		}
	}
}

func TestWithChunkHeadersLeavesChunksUnchangedWithoutHeader(t *testing.T) {
	in := chunkerWith(100, 10).Chunk("short text")
	if got := WithChunkHeaders("", in); got[0].Text != "short text" {
		t.Errorf("chunk text = %q, want unchanged", got[0].Text)
	}
}

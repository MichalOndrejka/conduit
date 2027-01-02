// Text chunker — Go port of app/rag/chunker.py.
package rag

import (
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/models"
)

var (
	sentenceEnd = regexp.MustCompile(`[.!?]\s+`)
	newline     = regexp.MustCompile(`\n`)
)

// TextChunker reads its sizes from *config.AppConfig on every call, like
// EmbeddingService, so a Max input tokens change on the Settings page
// shrinks the chunks of the next sync. A chunk sized at startup would
// otherwise be cut short by Embed until a restart, losing text.
type TextChunker struct {
	cfg *config.AppConfig

	mu          sync.Mutex
	warnedLimit int // the embed limit last warned about, so it logs once
}

func NewTextChunker(cfg *config.AppConfig) *TextChunker {
	c := &TextChunker{cfg: cfg}
	c.maxSize() // log a clamp at startup
	return c
}

// maxSize is the configured chunk size, clamped to what the embedding model
// accepts.
func (c *TextChunker) maxSize() int {
	cfg := c.cfg.Snapshot()
	size := cfg.Chunking.MaxChunkSize
	tokens := cfg.Embedding.MaxInputTokens
	limit := tokens * charsPerToken
	if size <= limit {
		return size
	}
	c.mu.Lock()
	if c.warnedLimit != limit {
		c.warnedLimit = limit
		log.Printf(
			"max_chunk_size (%d chars) exceeds the embedding model limit (%d tokens × %d chars/token = %d chars): chunks are %d chars",
			size, tokens, charsPerToken, limit, limit,
		)
	}
	c.mu.Unlock()
	return limit
}

func (c *TextChunker) overlap() int { return c.cfg.Snapshot().Chunking.Overlap }

// Chunk splits text into overlapping chunks no larger than maxSize characters.
//
// Break priority (same as the Python implementation):
//  1. Last sentence boundary ([.!?] followed by whitespace) inside the window
//  2. Last newline inside the window — natural for code
//  3. Hard character cut — absolute fallback
func (c *TextChunker) Chunk(text string) []models.TextChunk {
	return c.chunk(text, c.maxSize())
}

// ChunkDocument chunks doc's text, leaving room in every chunk for the
// header WithChunkHeaders adds when doc.ChunkHeader is set, so the final
// chunk text still fits the embedding model's input limit.
func (c *TextChunker) ChunkDocument(doc *models.SourceDocument) []models.TextChunk {
	if doc.ChunkHeader == "" {
		return c.Chunk(doc.Text)
	}
	reserve := len(formatChunkHeader(doc.ChunkHeader, maxHeaderChunkCount, maxHeaderChunkCount))
	return c.chunk(doc.Text, max(c.maxSize()-reserve, 1))
}

// maxHeaderChunkCount sizes the reserved "chunk k/N" part of a chunk header;
// a document never realistically splits into more chunks than this.
const maxHeaderChunkCount = 9999999

func formatChunkHeader(header string, index, total int) string {
	return fmt.Sprintf("[%s | chunk %d/%d]\n", header, index, total)
}

// WithChunkHeaders returns chunks with "[header | chunk k/N]" (k 1-based)
// prepended to each chunk's text; chunks are returned unchanged when header
// is empty.
func WithChunkHeaders(header string, chunks []models.TextChunk) []models.TextChunk {
	if header == "" {
		return chunks
	}
	out := make([]models.TextChunk, len(chunks))
	for i, ch := range chunks {
		ch.Text = formatChunkHeader(header, i+1, len(chunks)) + ch.Text
		out[i] = ch
	}
	return out
}

func (c *TextChunker) chunk(text string, maxSize int) []models.TextChunk {
	if text == "" {
		return nil
	}

	// Fast path: fits in one chunk
	if len(text) <= maxSize {
		return []models.TextChunk{{Text: text, Index: 0, StartOffset: 0, EndOffset: len(text)}}
	}

	var chunks []models.TextChunk
	start := 0
	idx := 0

	for start < len(text) {
		end := min(start+maxSize, len(text))

		if end < len(text) {
			window := text[start:end]

			// Priority 1: last sentence boundary
			bestBreak := -1
			for _, m := range sentenceEnd.FindAllStringIndex(window, -1) {
				bestBreak = m[1]
			}

			// Priority 2: last newline (crucial for code — keeps lines intact)
			if bestBreak < 0 {
				for _, m := range newline.FindAllStringIndex(window, -1) {
					bestBreak = m[1]
				}
			}

			// Reject a break too close to the start (< 25% of window) to
			// avoid tiny slivers that stall progress.
			minBreak := max(1, maxSize/4)
			if bestBreak >= 0 && bestBreak < minBreak {
				bestBreak = -1 // fall through to hard cut
			}

			if bestBreak >= 0 {
				end = start + bestBreak
			}
		}

		chunkText := strings.TrimSpace(text[start:end])
		if chunkText != "" {
			chunks = append(chunks, models.TextChunk{
				Text:        chunkText,
				Index:       idx,
				StartOffset: start,
				EndOffset:   end,
			})
			idx++
		}

		if end >= len(text) {
			break
		}

		// Advance with overlap — always move forward by at least 1 char
		start = max(start+1, end-c.overlap())
	}

	return chunks
}

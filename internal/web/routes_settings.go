// Settings handlers: MCP info, embedding/Qdrant/preprocessing config
// (persisted to config.json), service verification, and the danger zone.
//
// Connection-affecting changes (embedding, Qdrant) are written to config.json
// and take effect immediately — VectorStore and EmbeddingService both read
// the shared *config.AppConfig live on every call rather than capturing
// values at construction time, so no restart is needed. The one exception:
// if the same field is also set via environment variable, config.Load()
// re-applies that env var on top of config.json on every process start, so
// the env var wins again after any restart until it's unset (see
// docs/configuration.md's "Environment variables" section).
package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/embedstate"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/sourcemgmt"
	"github.com/MichalOndrejka/conduit/internal/usermsg"
)

// preprocSourceTypes drives the per-source-type toggles in the preprocessing
// form. Live types (Pipeline Run, Pull Request) are left out: they are read
// by their tools on every call, never embedded, so nothing is preprocessed.
var preprocSourceTypes = func() []struct{ Key, Label string } {
	var out []struct{ Key, Label string }
	for _, t := range sourcemgmt.Types {
		if !models.IsLiveType(t.Value) {
			out = append(out, struct{ Key, Label string }{t.Value, t.Label})
		}
	}
	return out
}()

// ── Page ────────────────────────────────────────────────────────────────────

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	type preprocTypeView struct {
		Label, FieldName string
		Checked          bool
	}
	types := make([]preprocTypeView, 0, len(preprocSourceTypes))
	for _, t := range preprocSourceTypes {
		checked, ok := s.cfg.Preprocessing.SourceTypes[t.Key]
		if !ok {
			checked = true // default-on when absent, like the Python template
		}
		types = append(types, preprocTypeView{
			Label:     t.Label,
			FieldName: "source_type_" + strings.ReplaceAll(t.Key, "-", "_"),
			Checked:   checked,
		})
	}
	s.render(w, s.settingsTmpl, "base", map[string]any{
		"Active":       "settings",
		"Cfg":          s.cfg,
		"ConfigPath":   config.Path(),
		"Credentials":  s.secrets.ListAll(),
		"PreprocTypes": types,
		"Notice":       r.URL.Query().Get("notice"),
		// What a search uses now (the config, or the default when unset).
		"PatternScanLimit":    s.cfg.PatternScanLimit(),
		"MaxPatternScanLimit": config.MaxPatternScanLimit,
	})
}

// ── Save: embedding ─────────────────────────────────────────────────────────

func (s *Server) handleSettingsEmbedding(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	dims, dimsOK := atoiStrict(r.FormValue("dimensions"))
	maxTokens, maxTokensOK := atoiStrict(r.FormValue("max_input_tokens"))
	if !dimsOK || dims <= 0 || !maxTokensOK || maxTokens <= 0 {
		http.Redirect(w, r, "/settings?notice=embedding_invalid", http.StatusSeeOther)
		return
	}
	old := s.cfg.Embedding
	ec := embeddingFromForm(r)

	// A change to anything that decides what the vectors are (the model, its
	// dimensions, the max input tokens that chunk and truncate the text, or
	// the server they come from) means existing vectors are stale: drop every
	// collection, experience memories included, and flag sources for
	// reindex. The recorded state also counts, so saving again retries a
	// drop that failed before.
	dataDir := config.DataDir(s.cfg)
	recorded, recordedOK, _ := embedstate.Load(dataDir)
	changed := old.Model != ec.Model || old.Dimensions != ec.Dimensions ||
		old.MaxInputTokens != ec.MaxInputTokens || old.BaseURL != ec.BaseURL ||
		(recordedOK && recorded.Differs(ec))

	s.cfg.Embedding = ec
	if err := config.Save(s.cfg); err != nil {
		httpError(w, err)
		return
	}

	notice := "embedding_saved"
	if changed {
		if err := embedstate.DropAll(r.Context(), s.vectors, s.sources, ec.Dimensions); err != nil {
			// The old state stays recorded, so the next save or start retries.
			log.Printf("warning: dropping embeddings after an embedding settings change: %v", err)
			notice = "embedding_saved_drop_failed"
		} else {
			// Record the new state so the startup check doesn't drop again.
			if err := embedstate.Save(dataDir, ec); err != nil {
				log.Printf("warning: recording embedding state: %v", err)
			}
			notice = "embedding_saved_dropped"
		}
	}
	http.Redirect(w, r, "/settings?notice="+notice, http.StatusSeeOther)
}

// ── Save: Qdrant ────────────────────────────────────────────────────────────

func (s *Server) handleSettingsQdrant(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	qdrantURL := strings.TrimSpace(r.FormValue("qdrant_url"))
	parsed, err := url.Parse(qdrantURL)
	if qdrantURL == "" || err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		http.Redirect(w, r, "/settings?notice=qdrant_invalid", http.StatusSeeOther)
		return
	}
	s.cfg.Qdrant = config.QdrantConfig{
		URL:    qdrantURL,
		APIKey: r.FormValue("qdrant_api_key"),
	}
	if err := config.Save(s.cfg); err != nil {
		httpError(w, err)
		return
	}
	http.Redirect(w, r, "/settings?notice=qdrant_saved", http.StatusSeeOther)
}

// ── Save: preprocessing ─────────────────────────────────────────────────────

func (s *Server) handleSettingsPreprocessing(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	pc := preprocessingFromForm(r)
	s.cfg.Preprocessing = pc
	if err := config.Save(s.cfg); err != nil {
		httpError(w, err)
		return
	}
	http.Redirect(w, r, "/settings?notice=preprocessing_saved", http.StatusSeeOther)
}

// ── Verify ──────────────────────────────────────────────────────────────────

func (s *Server) handleSettingsVerify(w http.ResponseWriter, r *http.Request) {
	// The verify forms are POSTed as multipart/form-data (new FormData(form)).
	// ParseForm alone would mark r.Form as populated from the (empty) query
	// string and never read the multipart body, leaving every field blank —
	// use ParseMultipartForm so r.FormValue actually sees the submitted values.
	_ = r.ParseMultipartForm(32 << 20)
	// Preprocessing verify runs a real chat completion on a local model, which
	// can take far longer than a connectivity check — CPU-only inference may
	// need to load the model into memory before it can reply at all.
	timeout := 15 * time.Second
	if r.PathValue("service") == "preprocessing" {
		timeout = 120 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	switch r.PathValue("service") {
	case "embedding":
		tmp := &config.AppConfig{Embedding: embeddingFromForm(r)}
		svc := rag.NewEmbeddingService(tmp)
		vec, err := svc.Embed(ctx, "connection test")
		if err != nil {
			s.writeVerifyError(w, err, usermsg.Embedding)
			return
		}
		writeVerify(w, true, fmt.Sprintf("OK — model returned %d-dim vector", len(vec)))
	case "qdrant":
		tmp := &config.AppConfig{Qdrant: config.QdrantConfig{
			URL:    r.FormValue("qdrant_url"),
			APIKey: r.FormValue("qdrant_api_key"),
		}}
		cols, err := rag.NewVectorStore(tmp).ListCollections(ctx)
		if err != nil {
			s.writeVerifyError(w, err, usermsg.VectorStore)
			return
		}
		writeVerify(w, true, fmt.Sprintf("Connected — %d collection(s)", len(cols)))
	case "preprocessing":
		tmp := &config.AppConfig{Preprocessing: preprocessingFromForm(r)}
		msg, err := rag.NewDocumentPreprocessor(tmp).Verify(ctx)
		if err != nil {
			s.writeVerifyError(w, err, usermsg.Preprocessing)
			return
		}
		writeVerify(w, true, msg)
	default:
		http.NotFound(w, r)
	}
}

// ── Danger zone ─────────────────────────────────────────────────────────────

func (s *Server) handleDeleteAllSources(w http.ResponseWriter, r *http.Request) {
	srcs, err := s.sources.ListAll()
	if err != nil {
		httpError(w, err)
		return
	}
	// Each source's vectors go first, and a source whose vectors can't be
	// removed is kept, so nothing indexed is left without its source.
	var failed []error
	for i := range srcs {
		if err := s.mgr.Delete(r.Context(), srcs[i].ID); err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", srcs[i].Name, err))
		}
	}
	if len(failed) > 0 {
		httpError(w, errors.Join(failed...))
		return
	}
	http.Redirect(w, r, "/settings?notice=sources_deleted", http.StatusSeeOther)
}

func (s *Server) handleDeleteAllExperiences(w http.ResponseWriter, r *http.Request) {
	s.recreateExperience(w, r, "experiences_deleted", "experiences_delete_failed")
}

func (s *Server) handleCleanSourceEmbeddings(w http.ResponseWriter, r *http.Request) {
	notice := "source_embeddings_cleaned"
	if err := s.dropSourceCollections(r.Context()); err != nil {
		log.Printf("warning: cleaning source embeddings: %v", err)
		notice = "source_embeddings_clean_failed"
	}
	http.Redirect(w, r, "/settings?notice="+notice, http.StatusSeeOther)
}

func (s *Server) handleCleanExperienceEmbeddings(w http.ResponseWriter, r *http.Request) {
	s.recreateExperience(w, r, "experience_embeddings_cleaned", "experience_embeddings_clean_failed")
}

// ── helpers ─────────────────────────────────────────────────────────────────

// dropSourceCollections empties every source collection and flags the sources
// for reindex. If Qdrant can't even be asked what exists, nothing was dropped
// and the sources keep their status.
func (s *Server) dropSourceCollections(ctx context.Context) error {
	existing, err := s.vectors.ListCollections(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, col := range models.AllCollections {
		if col != models.CollectionExperience && slices.Contains(existing, col) {
			errs = append(errs, s.vectors.DeleteCollection(ctx, col))
		}
	}
	errs = append(errs,
		// Recreated empty so search tools never see a missing collection.
		s.vectors.EnsureCollections(ctx, models.AllCollections, s.cfg.Embedding.Dimensions),
		s.sources.ResetAllSyncStatus("needs-reindex"),
	)
	return errors.Join(errs...)
}

// recreateExperience drops and recreates the experience collection, so it is
// emptied but never missing, and answers with the notice for how that went.
func (s *Server) recreateExperience(w http.ResponseWriter, r *http.Request, done, failed string) {
	notice := done
	err := s.vectors.DeleteCollection(r.Context(), models.CollectionExperience)
	if err == nil || errors.Is(err, rag.ErrCollectionNotFound) {
		err = s.vectors.CreateCollection(r.Context(), models.CollectionExperience, s.cfg.Embedding.Dimensions)
	}
	if err != nil {
		log.Printf("warning: emptying the experience collection: %v", err)
		notice = failed
	}
	http.Redirect(w, r, "/settings?notice="+notice, http.StatusSeeOther)
}

func embeddingFromForm(r *http.Request) config.EmbeddingConfig {
	return config.EmbeddingConfig{
		Model:          r.FormValue("model"),
		BaseURL:        r.FormValue("base_url"),
		Dimensions:     atoiOr(r.FormValue("dimensions"), 768),
		MaxInputTokens: atoiOr(r.FormValue("max_input_tokens"), 512),
	}
}

func preprocessingFromForm(r *http.Request) config.PreprocessingConfig {
	return config.PreprocessingConfig{
		Enabled:      r.FormValue("enabled") == "on",
		BaseURL:      r.FormValue("base_url"),
		Model:        r.FormValue("model"),
		SystemPrompt: r.FormValue("system_prompt"),
		SourceTypes:  sourceTypesFromForm(r),
	}
}

func sourceTypesFromForm(r *http.Request) map[string]bool {
	sourceTypes := make(map[string]bool, len(preprocSourceTypes))
	for _, t := range preprocSourceTypes {
		field := "source_type_" + strings.ReplaceAll(t.Key, "-", "_")
		sourceTypes[t.Key] = r.FormValue(field) == "on"
	}
	return sourceTypes
}

func writeVerify(w http.ResponseWriter, ok bool, msg string) {
	writeJSON(w, map[string]any{"ok": ok, "message": msg})
}

// writeVerifyError reports a failed Verify with the friendly explanation,
// keeping the raw error as "detail" for the result box's tooltip.
func (s *Server) writeVerifyError(w http.ResponseWriter, err error, service usermsg.Service) {
	writeJSON(w, map[string]any{"ok": false, "message": s.friendlyError(err.Error(), service), "detail": err.Error()})
}

func atoiOr(s string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return def
}

// atoiStrict parses s as a base-10 integer, returning ok=false for empty or
// non-numeric input (unlike atoiOr, which silently falls back to a default).
func atoiStrict(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	return n, err == nil
}

// ── Save: search ────────────────────────────────────────────────────────────

// handleSettingsSearch saves the search tunables. The search service reads
// them on every call, so they apply without a restart.
func (s *Server) handleSettingsSearch(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	limit, ok := atoiStrict(r.FormValue("pattern_scan_limit"))
	if !ok || limit < 1 || limit > config.MaxPatternScanLimit {
		http.Redirect(w, r, "/settings?notice=search_invalid", http.StatusSeeOther)
		return
	}
	s.cfg.Search.PatternScanLimit = limit
	if err := config.Save(s.cfg); err != nil {
		httpError(w, err)
		return
	}
	http.Redirect(w, r, "/settings?notice=search_saved", http.StatusSeeOther)
}

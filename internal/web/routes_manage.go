// Management handlers: source CRUD, sync control, credentials, export, and
// the PCA vector map. Write-side port of app/web/routes.py for the generic
// source model.
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/MichalOndrejka/conduit/internal/config"
	"github.com/MichalOndrejka/conduit/internal/memory"
	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/secrets"
	"github.com/MichalOndrejka/conduit/internal/sourcemgmt"
	"github.com/MichalOndrejka/conduit/internal/sources"
	"github.com/MichalOndrejka/conduit/internal/usermsg"
)

// adoRepoNamePattern extracts the repo name from a legacy AdoResource preset
// value (e.g. "git/repositories/MyRepo/items" or ".../commits") — sources
// saved before the dedicated repo-name field existed still pre-fill it.
var adoRepoNamePattern = regexp.MustCompile(`^git/repositories/([^/]+)/(?:items|commits)$`)

func adoRepoNameFromResource(resource string) string {
	m := adoRepoNamePattern.FindStringSubmatch(resource)
	if m == nil {
		return ""
	}
	if decoded, err := url.QueryUnescape(m[1]); err == nil {
		return decoded
	}
	return m[1]
}

// ── Source CRUD ─────────────────────────────────────────────────────────────

func (s *Server) renderSourceForm(w http.ResponseWriter, src *models.SourceDefinition, errMsg string) {
	// Which provider tab opens first: GitHub sources on GitHub; everything
	// else on Azure DevOps (the only API preset the form offers).
	tab := "ado"
	if src.GetConfig("Provider") == "github" {
		tab = "github"
	}
	// Credential dropdowns list stored credentials, plus (for an existing
	// source) any name its config references that isn't stored — otherwise
	// that reference is invisible in the UI and silently dropped on save,
	// since a <select> with no matching <option> just falls back to "".
	creds := s.secrets.ListAll()
	if src.ID != "" {
		seen := make(map[string]bool, len(creds))
		for _, c := range creds {
			seen[c.Name] = true
		}
		for _, m := range s.secrets.MissingReferences([]models.SourceDefinition{*src}) {
			if seen[m.CredentialName] {
				continue
			}
			seen[m.CredentialName] = true
			creds = append(creds, models.CredentialInfo{Name: m.CredentialName})
		}
	}

	// Back-fill AdoRepo from a legacy stored AdoResource for display only —
	// never persisted, so it doesn't overwrite a source's saved config until
	// the user actually re-saves the form.
	if src.GetConfig("AdoRepo") == "" {
		if repo := adoRepoNameFromResource(src.GetConfig("AdoResource")); repo != "" {
			cfg := make(map[string]string, len(src.Config)+1)
			for k, v := range src.Config {
				cfg[k] = v
			}
			cfg["AdoRepo"] = repo
			srcCopy := *src
			srcCopy.Config = cfg
			src = &srcCopy
		}
	}

	s.render(w, s.sourceFormTmpl, "base", map[string]any{
		"Active":      "sources",
		"Source":      src,
		"IsNew":       src.ID == "",
		"Error":       errMsg,
		"TypeLabel":   sourcemgmt.Label(src.Type),
		"Tab":         tab,
		"Credentials": creds,
		"Live":        models.IsLiveType(src.Type),
	})
}

// handleSourceCreateGet shows the type-picker tiles, or the configure form once
// a type is chosen (?type=…).
func (s *Server) handleSourceCreateGet(w http.ResponseWriter, r *http.Request) {
	t := r.URL.Query().Get("type")
	if t == "" {
		s.render(w, s.sourceNewTmpl, "base", map[string]any{
			"Active":      "sources",
			"SourceTypes": sourcemgmt.Types,
		})
		return
	}
	s.renderSourceForm(w, &models.SourceDefinition{Type: t, Config: map[string]string{}}, "")
}

func sourceFromForm(r *http.Request, existing *models.SourceDefinition) *models.SourceDefinition {
	src := existing
	if src == nil {
		src = &models.SourceDefinition{
			ID:         uuid.NewString(),
			SyncStatus: "idle",
		}
	}
	src.Name = strings.TrimSpace(r.FormValue("name"))
	src.Type = r.FormValue("type")
	provider := "api"
	if r.FormValue("provider") == "github" {
		provider = "github"
	}
	// ConfigKeys covers, for Azure DevOps, the platform-preset metadata (the
	// friendly ADO fields) too, so the source re-opens in the right tab; the
	// API source ignores those and runs only sourcemgmt.APIConfigKeys.
	cfg := map[string]string{"Provider": provider}
	for _, key := range sourcemgmt.ConfigKeys(provider) {
		if v := strings.TrimSpace(r.FormValue(key)); v != "" {
			cfg[key] = v
		}
	}
	src.Config = cfg
	return src
}

func (s *Server) handleSourceCreatePost(w http.ResponseWriter, r *http.Request) {
	src := sourceFromForm(r, nil)
	if src.Name == "" {
		s.renderSourceForm(w, src, "Name is required.")
		return
	}
	if msg := sourcemgmt.Validate(src.Type, src.Config); msg != "" {
		s.renderSourceForm(w, src, msg)
		return
	}
	if err := s.mgr.Save(r.Context(), "", src); err != nil {
		httpError(w, err)
		return
	}
	if r.FormValue("action") == "save_sync" {
		go s.sync.Sync(context.Background(), src.ID)
	}
	http.Redirect(w, r, "/sources", http.StatusSeeOther)
}

func (s *Server) handleSourceEditGet(w http.ResponseWriter, r *http.Request) {
	src, err := s.sources.Get(r.PathValue("id"))
	if err != nil {
		httpError(w, err)
		return
	}
	if src == nil {
		http.Redirect(w, r, "/sources", http.StatusFound)
		return
	}
	s.renderSourceForm(w, src, "")
}

func (s *Server) handleSourceEditPost(w http.ResponseWriter, r *http.Request) {
	existing, err := s.sources.Get(r.PathValue("id"))
	if err != nil {
		httpError(w, err)
		return
	}
	if existing == nil {
		http.Redirect(w, r, "/sources", http.StatusFound)
		return
	}
	// Capture before sourceFromForm mutates existing in place.
	oldCollection := sources.CollectionFor(existing)
	src := sourceFromForm(r, existing)
	if src.Name == "" {
		s.renderSourceForm(w, src, "Name is required.")
		return
	}
	if msg := sourcemgmt.Validate(src.Type, src.Config); msg != "" {
		s.renderSourceForm(w, src, msg)
		return
	}
	if err := s.mgr.Save(r.Context(), oldCollection, src); err != nil {
		httpError(w, err)
		return
	}
	if r.FormValue("action") == "save_sync" {
		go s.sync.Sync(context.Background(), src.ID)
	}
	http.Redirect(w, r, "/sources", http.StatusSeeOther)
}

// previewFetchLimit caps how many items handleSourcePreview returns per page
// — enough to sanity-check field mappings and auth without a full sync's
// cost (e.g. per-commit diff enrichment, paginated work-item batches).
const previewFetchLimit = 5

// previewMaxOffset caps how far the preview can paginate. FetchDocuments has
// no server-side "skip N" — each page re-fetches everything from the start
// up to offset+limit, so pagination cost grows with how far in the user
// goes; this keeps that bounded to what a real sync's default Top would
// fetch anyway (see defaultTop in internal/sources/api.go).
const previewMaxOffset = 500

// previewTimeout bounds how long a single preview fetch may run, so a slow or
// hung endpoint can't leave the form waiting indefinitely.
const previewTimeout = 20 * time.Second

// handleSourcePreview fetches a page of documents using the form's current
// (unsaved) configuration, so a source can be sanity-checked — auth, URL,
// field mappings — before it's created or synced for real. It never touches
// the stored source record.
func (s *Server) handleSourcePreview(w http.ResponseWriter, r *http.Request) {
	var existing *models.SourceDefinition
	if id := r.FormValue("id"); id != "" {
		existing, _ = s.sources.Get(id) // best-effort: falls back to a from-scratch source on any error
	}
	src := sourceFromForm(r, existing)
	if msg := sourcemgmt.Validate(src.Type, src.Config); msg != "" {
		writeJSON(w, map[string]any{"ok": false, "error": msg})
		return
	}

	offset := 0
	if o, err := strconv.Atoi(r.FormValue("offset")); err == nil && o > 0 {
		offset = o
	}
	if offset > previewMaxOffset {
		offset = previewMaxOffset
	}
	top := offset + previewFetchLimit + 1 // +1 so we can tell whether another page follows
	if top > previewMaxOffset {
		top = previewMaxOffset
	}
	src.Config["Top"] = strconv.Itoa(top)

	source, err := sources.New(src, s.secrets)
	if err != nil {
		s.writeJSONError(w, err, usermsg.Source)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), previewTimeout)
	defer cancel()
	docs, err := source.FetchDocuments(ctx, nil)
	if err != nil {
		s.writeJSONError(w, err, usermsg.Source)
		return
	}

	// A fetch shorter than what was asked for (top) means the source has no
	// more documents beyond it, so its length is the exact total. Otherwise
	// the source has at least that many and the true total is unknown (it
	// may exceed previewMaxOffset too), so the count is reported as a floor.
	total := len(docs)
	totalExact := total < top

	if offset < len(docs) {
		docs = docs[offset:]
	} else {
		docs = nil
	}
	hasMore := len(docs) > previewFetchLimit
	if hasMore {
		docs = docs[:previewFetchLimit]
	}

	type previewDoc struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	}
	out := make([]previewDoc, 0, len(docs))
	for _, d := range docs {
		title := d.Properties["title"]
		if title == "" {
			title = d.ID
		}
		out = append(out, previewDoc{Title: title, Text: rag.Truncate(d.Text, 800)})
	}
	writeJSON(w, map[string]any{
		"ok":         true,
		"documents":  out,
		"offset":     offset,
		"limit":      previewFetchLimit,
		"hasMore":    hasMore,
		"total":      total,
		"totalExact": totalExact,
	})
}

// handleAdoWorkItemTypes lists the work item types of the Azure DevOps
// project named in the form (organization, project, API version and
// credential, unsaved), for the work-item-type picker.
func (s *Server) handleAdoWorkItemTypes(w http.ResponseWriter, r *http.Request) {
	src := sourceFromForm(r, &models.SourceDefinition{})
	ctx, cancel := context.WithTimeout(r.Context(), previewTimeout)
	defer cancel()
	types, err := sources.AdoWorkItemTypes(ctx, src, s.secrets)
	if err != nil {
		s.writeJSONError(w, err, usermsg.Source)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "types": types})
}

// handleGitHubIssueTypes lists the issue types of the GitHub owner named in
// the form (server URL, owner, repository and token, unsaved), for the
// issue-type picker. available is false when the owner has no issue types.
func (s *Server) handleGitHubIssueTypes(w http.ResponseWriter, r *http.Request) {
	src := sourceFromForm(r, &models.SourceDefinition{})
	ctx, cancel := context.WithTimeout(r.Context(), previewTimeout)
	defer cancel()
	types, available, err := sources.GitHubIssueTypes(ctx, src, s.secrets)
	if err != nil {
		s.writeJSONError(w, err, usermsg.Source)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "types": types, "available": available})
}

// handleAdoRefs lists the branches and tags of the Azure DevOps repository
// named in the form (unsaved), for the version picker.
func (s *Server) handleAdoRefs(w http.ResponseWriter, r *http.Request) {
	s.writeRepoRefs(w, r, sources.AdoRepoRefs)
}

// handleGitHubRefs lists the branches and tags of the GitHub repository named
// in the form (unsaved), for the version picker.
func (s *Server) handleGitHubRefs(w http.ResponseWriter, r *http.Request) {
	s.writeRepoRefs(w, r, sources.GitHubRepoRefs)
}

func (s *Server) writeRepoRefs(w http.ResponseWriter, r *http.Request,
	list func(context.Context, *models.SourceDefinition, secrets.Reader) (sources.RepoRefs, error)) {
	src := sourceFromForm(r, &models.SourceDefinition{})
	ctx, cancel := context.WithTimeout(r.Context(), previewTimeout)
	defer cancel()
	refs, err := list(ctx, src, s.secrets)
	if err != nil {
		s.writeJSONError(w, err, usermsg.Source)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "default": refs.DefaultBranch, "branches": refs.Branches, "tags": refs.Tags})
}

// handleSourceDelete removes the source and its vectors, mirroring
// sources_delete_post in app/web/routes.py.
func (s *Server) handleSourceDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.Delete(r.Context(), r.PathValue("id")); err != nil {
		httpError(w, err)
		return
	}
	http.Redirect(w, r, "/sources", http.StatusSeeOther)
}

// handleSourceToggle flips a source's disabled flag. A disabled source is
// skipped by Sync (see syncsvc.Service.Sync) and greyed out in the list.
func (s *Server) handleSourceToggle(w http.ResponseWriter, r *http.Request) {
	src, err := s.sources.Get(r.PathValue("id"))
	if err != nil {
		httpError(w, err)
		return
	}
	if src == nil {
		http.Redirect(w, r, "/sources", http.StatusFound)
		return
	}
	src.Disabled = !src.Disabled
	if err := s.sources.Save(*src); err != nil {
		httpError(w, err)
		return
	}
	http.Redirect(w, r, "/sources", http.StatusSeeOther)
}

// ── Sync control ────────────────────────────────────────────────────────────

// handleSyncSelected syncs the given sources, for the Sources page's Sync
// and Sync All buttons.
func (s *Server) handleSyncSelected(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	ids := r.Form["ids"]
	go s.sync.SyncSelected(context.Background(), ids)
	http.Redirect(w, r, "/sources", http.StatusSeeOther)
}

// parallelOptions are the choices of the Sources page's sync-at-once
// picker.
func parallelOptions() []int {
	var out []int
	for n := config.MinSyncParallel; n <= config.MaxSyncParallel; n++ {
		out = append(out, n)
	}
	return out
}

// handleSyncParallel sets how many sources sync at once, from the picker
// beside Sync All. It applies to the syncs already queued too.
func (s *Server) handleSyncParallel(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.FormValue("parallel"))
	if err != nil || n < config.MinSyncParallel || n > config.MaxSyncParallel {
		http.Error(w, fmt.Sprintf("parallel must be %d to %d", config.MinSyncParallel, config.MaxSyncParallel), http.StatusBadRequest)
		return
	}
	s.cfg.Sync.Parallel = n
	if err := config.Save(s.cfg); err != nil {
		httpError(w, err)
		return
	}
	s.sync.SetParallel(n)
	writeJSON(w, map[string]any{"ok": true, "parallel": n})
}

func (s *Server) handleSyncPause(w http.ResponseWriter, r *http.Request) {
	s.sync.Control().Pause(r.PathValue("id"))
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleSyncResume(w http.ResponseWriter, r *http.Request) {
	s.sync.Control().Resume(r.PathValue("id"))
	writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) handleSyncCancel(w http.ResponseWriter, r *http.Request) {
	s.sync.Control().RequestCancel(r.PathValue("id"))
	writeJSON(w, map[string]bool{"ok": true})
}

// ── Export ──────────────────────────────────────────────────────────────────

func (s *Server) handleExport(w http.ResponseWriter, _ *http.Request) {
	stripped, err := s.sources.ExportStripped()
	if err != nil {
		httpError(w, err)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="conduit-sources.json"`)
	writeJSON(w, stripped)
}

// handleImport reads an uploaded export file strictly (sourcemgmt.ParseImport)
// and adds its sources, re-rendering the Sources page with a result banner.
// Any invalid source fails the whole file: nothing is imported.
func (s *Server) handleImport(w http.ResponseWriter, r *http.Request) {
	file, _, err := r.FormFile("file")
	if err != nil {
		s.renderIndex(w, r, "", "Import failed: no file uploaded.")
		return
	}
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, 32<<20)) // 32 MiB cap
	if err != nil {
		s.renderIndex(w, r, "", "Import failed: "+err.Error())
		return
	}
	parsed, err := sourcemgmt.ParseImport(data)
	if err != nil {
		s.renderIndex(w, r, "", "Import failed, nothing was imported: "+err.Error())
		return
	}
	count, err := s.sources.Import(parsed)
	if err != nil {
		s.renderIndex(w, r, "", "Import failed: "+err.Error())
		return
	}
	s.renderIndex(w, r, fmt.Sprintf(
		"Imported %d source(s). Add credentials at /credentials, then edit each source to assign them before syncing.",
		count), "")
}

// ── Credentials ─────────────────────────────────────────────────────────────

func (s *Server) renderCredentials(w http.ResponseWriter, errMsg string) {
	creds := s.secrets.ListAll()
	srcs, _ := s.sources.ListAll()
	type credView struct {
		models.CredentialInfo
		UsedBy     []string
		UsedByList string // tooltip text: the count is shown, the names are here
	}
	views := make([]credView, 0, len(creds))
	for _, c := range creds {
		usedBy := s.secrets.SourcesUsing(c.Name, srcs)
		views = append(views, credView{
			CredentialInfo: c,
			UsedBy:         usedBy,
			UsedByList:     "Used by: " + strings.Join(usedBy, ", "),
		})
	}
	s.render(w, s.credsTmpl, "base", map[string]any{
		"Active":      "credentials",
		"Credentials": views,
		"Missing":     groupMissing(s.secrets.MissingReferences(srcs)),
		"Error":       errMsg,
	})
}

func (s *Server) handleCredentials(w http.ResponseWriter, _ *http.Request) {
	s.renderCredentials(w, "")
}

// handleCredentialCreateGet shows the "Add credential" form, the Credentials
// page's equivalent of /sources/create.
// missingCredential is one credential name that sources reference but the
// store doesn't hold, with the sources that need it.
type missingCredential struct {
	Name    string
	Sources []string
}

// SourceList is the tooltip text: the sources that need the credential.
func (m missingCredential) SourceList() string { return "Needed by: " + strings.Join(m.Sources, ", ") }

// groupMissing folds the per-source missing references into one entry per
// credential name (in first-seen order), so importing many sources that
// share a credential shows it once.
func groupMissing(refs []secrets.MissingReference) []missingCredential {
	var out []missingCredential
	index := map[string]int{}
	for _, r := range refs {
		i, ok := index[r.CredentialName]
		if !ok {
			i = len(out)
			index[r.CredentialName] = i
			out = append(out, missingCredential{Name: r.CredentialName})
		}
		if !slices.Contains(out[i].Sources, r.SourceName) {
			out[i].Sources = append(out[i].Sources, r.SourceName)
		}
	}
	return out
}

// handleCredentialCreateGet shows the add form; ?name= prefills the name, for
// the Credentials page's Create button next to a missing credential.
func (s *Server) handleCredentialCreateGet(w http.ResponseWriter, r *http.Request) {
	s.render(w, s.credsNewTmpl, "base", map[string]any{
		"Active": "credentials",
		"Name":   r.URL.Query().Get("name"),
	})
}

func (s *Server) handleCredentialCreate(w http.ResponseWriter, r *http.Request) {
	err := s.secrets.Create(r.FormValue("name"), r.FormValue("value"))
	if err != nil {
		s.render(w, s.credsNewTmpl, "base", map[string]any{
			"Active": "credentials",
			"Name":   r.FormValue("name"),
			"Error":  err.Error(),
		})
		return
	}
	http.Redirect(w, r, "/credentials", http.StatusSeeOther)
}

func (s *Server) handleCredentialEdit(w http.ResponseWriter, r *http.Request) {
	oldName := r.PathValue("name")
	newName := r.FormValue("name")
	renamed, err := s.secrets.Update(oldName, newName, r.FormValue("value"))
	if err != nil {
		s.renderCredentials(w, err.Error())
		return
	}
	if renamed != "" && renamed != newName {
		// Cascade the rename into source configs, like the Python app.
		if err := s.sources.RenameCredentialReferences(renamed, strings.TrimSpace(newName)); err != nil {
			httpError(w, err)
			return
		}
	}
	http.Redirect(w, r, "/credentials", http.StatusSeeOther)
}

func (s *Server) handleCredentialDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.secrets.Delete(r.PathValue("name")); err != nil {
		s.renderCredentials(w, err.Error())
		return
	}
	http.Redirect(w, r, "/credentials", http.StatusSeeOther)
}

// ── Vector map (PCA) ────────────────────────────────────────────────────────

func (s *Server) handleMap(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{
		"Active":    "sources",
		"Kind":      "sources",
		"BackHref":  "/sources",
		"BackLabel": "Sources",
		"EmptyText": "No completed sources with vectors yet.",
	}
	if r.URL.Query().Get("kind") == "experience" {
		data["Active"] = "experience"
		data["Kind"] = "experience"
		data["BackHref"] = "/experience"
		data["BackLabel"] = "Experience"
		data["EmptyText"] = "No experience entries with vectors yet."
	}
	s.render(w, s.mapTmpl, "base", data)
}

// handleMapData ports /api/map-data: samples vectors per completed source (or,
// with ?kind=experience, the experience collection instead), and projects
// them to 2D with PCA (UMAP intentionally dropped — no Go impl).
func (s *Server) handleMapData(w http.ResponseWriter, r *http.Request) {
	type mapPoint struct {
		X      float64 `json:"x"`
		Y      float64 `json:"y"`
		Source string  `json:"source"`
		Title  string  `json:"title"`
	}

	if qdrant := s.health.Qdrant(); qdrant.Status != "ready" {
		msg := "unreachable"
		if qdrant.Message != "" {
			msg = qdrant.Message
		}
		writeJSON(w, map[string]any{"points": []mapPoint{}, "qdrant_error": msg})
		return
	}

	var vectors [][]float32
	var meta []mapPoint

	if r.URL.Query().Get("kind") == "experience" {
		const maxSamples = 500
		points, _, err := s.vectors.Scroll(r.Context(), memory.Collection, nil, maxSamples, nil, true)
		if err != nil {
			httpError(w, err)
			return
		}
		for _, p := range points {
			vec := decodeVector(p.Vector)
			if vec == nil {
				continue
			}
			situation, _ := p.Payload[models.PayloadText].(string)
			vectors = append(vectors, vec)
			meta = append(meta, mapPoint{Source: "Experience", Title: firstLine(situation, 80)})
		}
	} else {
		srcs, err := s.sources.ListAll()
		if err != nil {
			httpError(w, err)
			return
		}

		const samplesPerSource = 200
		for i := range srcs {
			src := &srcs[i]
			if src.SyncStatus != "completed" || models.IsLiveType(src.Type) {
				continue
			}
			collection := sources.CollectionFor(src)
			filter := &rag.Filter{Must: []rag.FieldCondition{{
				Key: models.TagKey("source_id"), Match: rag.Match{Value: src.ID},
			}}}
			points, _, err := s.vectors.Scroll(r.Context(), collection, filter, samplesPerSource, nil, true)
			if err != nil {
				continue
			}
			for _, p := range points {
				vec := decodeVector(p.Vector)
				if vec == nil {
					continue
				}
				title, _ := p.Payload[models.PropKey("title")].(string)
				if title == "" {
					if text, ok := p.Payload[models.PayloadText].(string); ok {
						title = firstLine(text, 80)
					}
				}
				vectors = append(vectors, vec)
				meta = append(meta, mapPoint{Source: src.Name, Title: title})
			}
		}
	}

	coords := rag.PCA2D(vectors)
	for i := range meta {
		meta[i].X = coords[i][0]
		meta[i].Y = coords[i][1]
	}
	writeJSON(w, map[string]any{"points": meta, "method": "pca"})
}

func firstLine(text string, maxLen int) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = text[:i]
	}
	if len(text) > maxLen {
		text = text[:maxLen] + "…"
	}
	return text
}

// decodeVector handles both Qdrant vector encodings: a plain array, or a
// named-vector object (take the first entry), mirroring get_all_with_vectors
// in app/memory/service.py.
func decodeVector(raw json.RawMessage) []float32 {
	if len(raw) == 0 {
		return nil
	}
	var vec []float32
	if err := json.Unmarshal(raw, &vec); err == nil {
		return vec
	}
	var named map[string][]float32
	if err := json.Unmarshal(raw, &named); err == nil {
		for _, v := range named {
			return v
		}
	}
	return nil
}

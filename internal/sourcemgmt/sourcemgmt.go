// Package sourcemgmt holds the source-config rules shared by the web UI and
// the source_manage MCP tool: which source types and config keys exist, how
// a config is validated, and how saving or deleting a source keeps its
// indexed vectors consistent.
package sourcemgmt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/MichalOndrejka/conduit/internal/models"
	"github.com/MichalOndrejka/conduit/internal/rag"
	"github.com/MichalOndrejka/conduit/internal/secrets"
	"github.com/MichalOndrejka/conduit/internal/sources"
	"github.com/MichalOndrejka/conduit/internal/store"
)

// TypeInfo describes a source type: a generic domain category that routes to
// a Qdrant collection (not provider-specific).
type TypeInfo struct{ Value, Label, Description string }

// Types drives the UI's type-picker tiles and the MCP tool's type list. A
// Label is the type's search tool name in Title Case (search_source_code →
// Source Code), the one name every page, message and doc uses for it.
var Types = []TypeInfo{
	{models.SourceBacklog, "Backlog", "Bugs, tasks, defects and issues being worked on, from a work-tracking system. Requirements, stories and test cases go in a Requirement source."},
	{models.SourceRequirements, "Requirement", "Product and software requirements, risks, specifications and test cases."},
	{models.SourceGitCommits, "Commit", "Commit history and messages from a repository."},
	{models.SourcePipelineRun, "Pipeline Run", "Build pipelines whose runs, steps, logs and tests are read live. Not synced."},
	{models.SourcePullRequest, "Pull Request", "A repository whose pull requests, diffs and comment threads are read live. Not synced."},
	{models.SourceCodeRepo, "Source Code", "Application source files from a repository."},
	{models.SourceTestCodeRepo, "Test Code", "Automated test and spec files from a repository."},
	{models.SourceDocumentation, "Documentation", "Wiki pages or documentation files from a repository."},
}

// Label returns a type's display name, or the type itself if unknown.
func Label(t string) string {
	for _, st := range Types {
		if st.Value == t {
			return st.Label
		}
	}
	return t
}

// ValidType reports whether t is one of Types.
func ValidType(t string) bool {
	for _, st := range Types {
		if st.Value == t {
			return true
		}
	}
	return false
}

// APIConfigKeys are the generic API source's config fields. Credential
// fields (CredentialKeys) store credential *names*, never secret values.
var APIConfigKeys = []string{
	"Url", "HttpMethod", "Body", "Headers", "AuthType",
	"Token", "Username", "Password", "ApiKeyHeader", "ApiKeyValue",
	"ItemsPath", "IdField", "TitleField", "ContentFields", "WebUrlField",
	"NextUrlPath", "Top", "VerifySSL",
	"Branch", "Tags", "PathFilter", "WorkItemTypes", "AreaPaths",
	"FetchMode", "DefinitionId", "PipelineFolder", "Runs",
}

// PresetConfigKeys are UI-only fields the friendly platform forms (e.g. Azure
// DevOps) store so an existing source re-opens in the right tab, pre-filled.
// The backend ignores them — execution is driven entirely by APIConfigKeys,
// so any platform is "just a generic HTTP source" (see internal/sources/source.go).
var PresetConfigKeys = []string{
	"Platform", "AdoOrg", "AdoProject", "AdoApiVersion", "AdoResource", "AdoRepo", "AdoQuery",
}

// GitHubConfigKeys are the GitHub source's config fields (see
// internal/sources/github.go). Token names a stored credential.
var GitHubConfigKeys = []string{
	"GitHubUrl", "GitHubOwner", "GitHubRepo", "Token", "Branch", "Tags", "PathFilter",
	"Top", "FetchMode", "WorkItemTypes", "Labels", "Workflow", "Runs", "VerifySSL",
}

// Providers are the values of the Provider config key: "api" runs the
// generic API source behind the Azure DevOps form, "github" the GitHub
// source.
var Providers = []string{"api", "github"}

// ConfigKeys returns the config fields of provider.
func ConfigKeys(provider string) []string {
	if provider == "github" {
		return GitHubConfigKeys
	}
	return append(append([]string{}, APIConfigKeys...), PresetConfigKeys...)
}

// CredentialKeys are the config fields that name a stored credential.
var CredentialKeys = []string{"Token", "Password", "ApiKeyValue"}

var authTypes = []string{"none", "bearer", "basic", "apikey"}

// Validate checks provider-specific fields, returning a user-facing error
// message, or "" if the config is valid.
func Validate(srcType string, cfg map[string]string) string {
	switch cfg["Provider"] {
	case "github":
		return validateGitHub(srcType, cfg)
	case "api":
		if cfg["Platform"] == "ado" && cfg["AdoProject"] == "" {
			return "Project is required for Azure DevOps sources."
		}
		if a := cfg["AuthType"]; a != "" && !slices.Contains(authTypes, strings.ToLower(a)) {
			return "Auth type must be none, bearer, basic or apikey."
		}
		if srcType == models.SourcePipelineRun {
			if cfg["Platform"] != "ado" {
				return "Pipeline Run sources require the Azure DevOps provider."
			}
			ids, folder := strings.TrimSpace(cfg["DefinitionId"]), strings.TrimSpace(cfg["PipelineFolder"])
			switch {
			case ids != "" && folder != "":
				return "Give either pipeline definition IDs (DefinitionId) or a pipeline folder (PipelineFolder), not both."
			case folder != "":
			case ids == "":
				return "Pipeline definition IDs (DefinitionId) or a pipeline folder (PipelineFolder) is required."
			default:
				if _, err := sources.ParseDefinitionIDs(ids); err != nil {
					return "Pipeline definition IDs must be positive numbers, separated by commas."
				}
			}
			if msg := validateRuns(cfg); msg != "" {
				return msg
			}
		}
		u, err := url.Parse(cfg["Url"])
		if cfg["Url"] == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "URL must be a valid http(s) URL."
		}
		if top := cfg["Top"]; top != "" {
			if n, err := strconv.Atoi(top); err != nil || n <= 0 {
				return "Max items must be a positive number."
			}
		}
		if srcType == models.SourcePullRequest {
			if cfg["Platform"] != "ado" {
				return "Pull Request sources require the Azure DevOps provider."
			}
			if strings.TrimSpace(cfg["AdoRepo"]) == "" {
				return "Repository is required for Pull Request sources."
			}
		}
		if srcType == models.SourceGitCommits {
			if _, ok := sources.AdoRepoAPIBase(cfg["Url"]); !ok {
				return "Commit sources require an Azure DevOps commits API URL (…/_apis/git/repositories/{repo}/commits) — diffs are always fetched for this source type."
			}
		}
		if srcType == models.SourceCodeRepo || srcType == models.SourceTestCodeRepo {
			if _, ok := sources.AdoItemsAPIBase(cfg["Url"]); !ok {
				return fmt.Sprintf("%s sources require an Azure DevOps items API URL (…/_apis/git/repositories/{repo}/items) — file content is always fetched for this source type.", Label(srcType))
			}
		}
		if body := cfg["Body"]; body != "" && !json.Valid([]byte(body)) {
			return "POST body must be valid JSON."
		}
		for _, line := range strings.Split(cfg["Headers"], "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.Contains(line, ":") {
				return `Headers must be one "Name: value" pair per line.`
			}
		}
	case "", "custom":
		// Legacy configs already stored (Python era, before Provider) run as
		// API sources unchecked. Import no longer accepts them (ParseImport).
	default:
		return fmt.Sprintf("Provider must be one of %s.", strings.Join(Providers, ", "))
	}
	return ""
}

func validateGitHub(srcType string, cfg map[string]string) string {
	if _, _, err := sources.GitHubBases(cfg["GitHubUrl"]); err != nil {
		return "GitHub server URL must be a valid http(s) URL."
	}
	if strings.TrimSpace(cfg["GitHubOwner"]) == "" {
		return "Owner is required for GitHub sources."
	}
	if strings.TrimSpace(cfg["GitHubRepo"]) == "" {
		return "Repository is required for GitHub sources."
	}
	if top := cfg["Top"]; top != "" {
		if n, err := strconv.Atoi(top); err != nil || n <= 0 {
			return "Max items must be a positive number."
		}
	}
	if srcType == models.SourcePipelineRun {
		if len(sources.SplitPipelineList(cfg["Workflow"])) == 0 {
			return "Workflow is required: one or more file names (e.g. ci.yml) or numeric IDs, separated by commas."
		}
		return validateRuns(cfg)
	}
	return ""
}

// validateRuns checks the optional Runs field: how many runs a listing
// returns by default.
func validateRuns(cfg map[string]string) string {
	v := strings.TrimSpace(cfg["Runs"])
	if v == "" {
		return ""
	}
	if n, err := strconv.Atoi(v); err != nil || n <= 0 || n > sources.MaxPipelineRuns {
		return fmt.Sprintf("Runs must be a number from 1 to %d.", sources.MaxPipelineRuns)
	}
	return ""
}

// Manager saves and deletes sources while keeping their indexed vectors
// consistent.
type Manager struct {
	sources *store.SourceConfigStore
	vectors *rag.VectorStore
	secrets *secrets.Store
}

func New(sourceStore *store.SourceConfigStore, vectors *rag.VectorStore, secretsStore *secrets.Store) *Manager {
	return &Manager{sources: sourceStore, vectors: vectors, secrets: secretsStore}
}

func (m *Manager) ListAll() ([]models.SourceDefinition, error) { return m.sources.ListAll() }

func (m *Manager) Get(id string) (*models.SourceDefinition, error) { return m.sources.Get(id) }

// CredentialNames lists stored credential names (never their values).
func (m *Manager) CredentialNames() []string {
	creds := m.secrets.ListAll()
	names := make([]string, len(creds))
	for i, c := range creds {
		names[i] = c.Name
	}
	return names
}

// Save stores src. oldCollection is the collection src was indexed into
// before this edit ("" for a new source). A type/provider change moves the
// source to a different collection, so its vectors in the old one are
// removed — otherwise they'd keep surfacing in the old search tool forever
// (a re-sync only replaces within the new collection) — and it's reset to
// idle for a fresh sync.
func (m *Manager) Save(ctx context.Context, oldCollection string, src *models.SourceDefinition) error {
	if models.IsLiveType(src.Type) {
		// Nothing of a live source is synced: no status to keep.
		src.SyncStatus, src.LastSyncedAt, src.SyncError, src.SyncErrorPhase = "idle", nil, nil, nil
	}
	if oldCollection != "" && sources.CollectionFor(src) != oldCollection {
		if err := m.vectors.DeleteByFilter(ctx, oldCollection, sourceFilter(src.ID)); err != nil {
			log.Printf("warning: could not clean up vectors in %s after collection change: %v", oldCollection, err)
		}
		src.SyncStatus = "idle"
		src.LastSyncedAt = nil
	}
	return m.sources.Save(*src)
}

// Delete removes a source's indexed vectors and then the source record
// itself. If the vectors can't be removed the source is kept and the error
// returned, so the delete can be retried — the record is the only handle on
// them. A missing source is not an error.
func (m *Manager) Delete(ctx context.Context, id string) error {
	src, err := m.sources.Get(id)
	if err != nil {
		return err
	}
	if src == nil {
		return nil
	}
	// Every source collection, not only the current type's: a type change
	// whose cleanup failed can have left points in another.
	for _, coll := range models.AllCollections {
		if coll == models.CollectionExperience {
			continue
		}
		if err := m.vectors.DeleteByFilter(ctx, coll, sourceFilter(src.ID)); err != nil && !errors.Is(err, rag.ErrCollectionNotFound) {
			return fmt.Errorf("removing the source's indexed data from %s (the source was kept; try again): %w", coll, err)
		}
	}
	return m.sources.Delete(src.ID)
}

// IndexedChunks counts the source's indexed chunks (0 on error, and for a
// live source, which has none).
func (m *Manager) IndexedChunks(ctx context.Context, src *models.SourceDefinition) int {
	coll := sources.CollectionFor(src)
	if coll == "" {
		return 0
	}
	return m.vectors.Count(ctx, coll, sourceFilter(src.ID))
}

func sourceFilter(id string) *rag.Filter {
	return &rag.Filter{Must: []rag.FieldCondition{{
		Key: models.TagKey("source_id"), Match: rag.Match{Value: id},
	}}}
}

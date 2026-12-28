package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func (f *fakeGitHub) pipeline(t *testing.T, cfg map[string]string) *PipelineProvider {
	t.Helper()
	full := map[string]string{
		"Provider": "github", "GitHubUrl": f.srv.URL, "GitHubOwner": "acme", "GitHubRepo": "app", "Token": "gh", "Workflow": "ci.yml",
	}
	for k, v := range cfg {
		full[k] = v
	}
	p, err := PipelineProviderFor(&models.SourceDefinition{ID: "s", Name: "GH", Type: models.SourcePipelineRun, Config: full}, fakeSecrets{"gh": "tok"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGitHubPipelineList(t *testing.T) {
	f := newFakeGitHub(t)
	f.HandleFunc("/api/v3/repos/acme/app/actions/workflows/ci.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("per_page") != "5" || q.Get("status") != "failure" || q.Get("branch") != "main" || q.Get("event") != "push" {
			t.Errorf("query = %v", q)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []any{
			map[string]any{"id": 11, "name": "CI", "run_number": 7, "run_attempt": 1, "status": "completed", "conclusion": "failure",
				"head_branch": "main", "head_sha": "abc", "event": "push", "actor": map[string]any{"login": "jane"},
				"run_started_at": "2026-10-01T10:00:00Z", "updated_at": "2026-10-01T10:05:00Z"},
		}})
	})
	runs, err := f.pipeline(t, nil).List(context.Background(), PipelineRunFilter{Result: "failure", Branch: "refs/heads/main", Reason: "push"})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Number != "7" || runs[0].Duration != "5m0s" || runs[0].RequestedFor != "jane" ||
		runs[0].WebURL != f.srv.URL+"/acme/app/actions/runs/11" {
		t.Fatalf("runs = %+v", runs)
	}
}

// Several workflows: each is listed, and the runs are merged newest first
// and cut to the requested number.
func TestGitHubPipelineListSeveralWorkflows(t *testing.T) {
	f := newFakeGitHub(t)
	run := func(id int, created string) map[string]any {
		return map[string]any{"id": id, "name": "W", "run_number": id, "status": "completed", "conclusion": "success", "created_at": created}
	}
	f.HandleFunc("/api/v3/repos/acme/app/actions/workflows/ci.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []any{run(3, "2026-10-03T00:00:00Z"), run(1, "2026-10-01T00:00:00Z")}})
	})
	f.HandleFunc("/api/v3/repos/acme/app/actions/workflows/release.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []any{run(4, "2026-10-04T00:00:00Z"), run(2, "2026-10-02T00:00:00Z")}})
	})
	runs, err := f.pipeline(t, map[string]string{"Workflow": "ci.yml, release.yml"}).List(context.Background(), PipelineRunFilter{Top: 3})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	if fmt.Sprint(ids) != "[4 3 2]" {
		t.Errorf("ids = %v, want [4 3 2]", ids)
	}
}

// pipelines reads each workflow; list's pipeline filter takes a workflow's
// file and lists that workflow's runs only, by its id.
func TestGitHubPipelinePipelinesAndFilter(t *testing.T) {
	f := newFakeGitHub(t)
	f.handleJSON("/actions/workflows/ci.yml", map[string]any{"id": 77, "name": "CI", "path": ".github/workflows/ci.yml", "html_url": "https://gh/ci"})
	f.handleJSON("/actions/workflows/release.yml", map[string]any{"id": 78, "name": "Release", "path": ".github/workflows/release.yml"})
	var listed []string
	f.HandleFunc("/api/v3/repos/acme/app/actions/workflows/78/runs", func(w http.ResponseWriter, r *http.Request) {
		listed = append(listed, r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []any{
			map[string]any{"id": 5, "name": "Release", "run_number": 5, "status": "completed", "conclusion": "success"}}})
	})
	p := f.pipeline(t, map[string]string{"Workflow": "ci.yml, release.yml"})
	infos, _, err := p.Pipelines(context.Background())
	if err != nil || len(infos) != 2 || infos[0].ID != 77 || infos[0].File != "ci.yml" || infos[1].Name != "Release" {
		t.Fatalf("pipelines = %+v, %v", infos, err)
	}
	runs, err := p.List(context.Background(), PipelineRunFilter{Pipeline: "Release.yml"})
	if err != nil || len(runs) != 1 || runs[0].ID != 5 || len(listed) != 1 {
		t.Fatalf("runs = %+v, %v, listed %v", runs, err, listed)
	}
}

// A run re-run to green still lists attempt 1's failed job with its
// annotations; its log is read on request; changes come from comparing with
// the previous run on the branch.
func TestGitHubPipelineGetAndLog(t *testing.T) {
	f := newFakeGitHub(t)
	f.handleJSON("/actions/runs/21", map[string]any{"id": 21, "name": "CI", "run_number": 9, "run_attempt": 2, "workflow_id": 77, "path": ".github/workflows/ci.yml",
		"status": "completed", "conclusion": "success", "head_branch": "main", "head_sha": "new", "created_at": "2026-10-02T10:00:00Z",
		"updated_at": "2026-10-02T10:09:00Z"})
	f.HandleFunc("/api/v3/repos/acme/app/actions/runs/21/jobs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filter") != "all" {
			t.Errorf("jobs filter = %q, want all attempts", r.URL.Query().Get("filter"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jobs": []any{
			map[string]any{"id": 202, "name": "test", "run_attempt": 2, "conclusion": "success"},
			map[string]any{"id": 201, "name": "test", "run_attempt": 1, "conclusion": "failure",
				"steps": []any{map[string]any{"name": "go test", "conclusion": "failure"}}},
		}})
	})
	f.handleJSON("/check-runs/201/annotations", []any{map[string]any{"path": "a_test.go", "start_line": 12,
		"annotation_level": "failure", "message": "expected 1, got 2"}})
	f.HandleFunc("/api/v3/repos/acme/app/actions/workflows/77/runs", func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("branch") != "main" || q.Get("created") != "<2026-10-02T10:00:00Z" {
			t.Errorf("previous-run query = %v", q)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []any{map[string]any{"id": 20, "head_sha": "old"}}})
	})
	f.handleJSON("/compare/old...new", map[string]any{"total_commits": 1, "commits": []any{
		map[string]any{"sha": "new", "commit": map[string]any{"message": "Fix race\n\nbody", "author": map[string]any{"name": "Jane", "email": "j@x"}}},
	}})
	f.handleJSON("/actions/jobs/201", map[string]any{"id": 201, "run_id": 21})
	f.handleJSON("/actions/jobs/9", map[string]any{"id": 9, "run_id": 21})
	f.handleJSON("/actions/jobs/500", map[string]any{"id": 500, "run_id": 77}) // another run's
	logs := 0
	f.HandleFunc("/api/v3/repos/acme/app/actions/jobs/201/logs", func(w http.ResponseWriter, r *http.Request) {
		logs++
		fmt.Fprint(w, "2026-10-02T10:00:01.0000000Z --- FAIL: TestRace\n")
	})
	f.HandleFunc("/api/v3/repos/acme/app/actions/jobs/9/logs", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "gone", http.StatusGone)
	})

	p := f.pipeline(t, nil)
	run, _, err := p.Get(context.Background(), 21)
	if err != nil {
		t.Fatal(err)
	}
	// steps lists every job of every attempt, green ones too, and each job's
	// steps with the job's log id; GitHub has no tests to list.
	steps, _, err := p.Steps(context.Background(), 21)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range steps {
		got = append(got, fmt.Sprintf("%s|%s|%d|%s|%d", s.Type, s.Path, s.Attempt, s.Result, s.LogID))
	}
	if fmt.Sprint(got) != "[job|test|2|success|202 job|test|1|failure|201 step|test > go test|1|failure|201]" {
		t.Errorf("steps = %v", got)
	}
	if _, _, err := p.Tests(context.Background(), 21); err == nil {
		t.Error("GitHub tests: want an error")
	}
	if run.Attempts != 2 || len(run.FailedSteps) != 1 || run.FailedSteps[0].LogID != 201 || run.FailedSteps[0].Attempt != 1 ||
		strings.Join(run.FailedSteps[0].FailedTasks, ",") != "go test" {
		t.Fatalf("steps = %+v", run.FailedSteps)
	}
	if len(run.Issues) != 1 || run.Issues[0] != "[failure] test (attempt 1): expected 1, got 2 (a_test.go:12)" {
		t.Errorf("issues = %v", run.Issues)
	}
	if len(run.Changes) != 1 || run.Changes[0].Message != "Fix race" || run.Changes[0].Author != "Jane <j@x>" {
		t.Errorf("changes = %+v", run.Changes)
	}
	if logs != 0 {
		t.Error("get must not read logs")
	}

	for range 2 {
		text, _, err := p.Log(context.Background(), 21, 201)
		if err != nil || text != "--- FAIL: TestRace" {
			t.Fatalf("log = %q, %v", text, err)
		}
	}
	if logs != 1 {
		t.Errorf("log read %d times, want once (cached)", logs)
	}
	if text, _, err := p.Log(context.Background(), 21, 9); err != nil || !strings.Contains(text, "no longer available on GitHub: HTTP 410") {
		t.Errorf("expired log = %q, %v", text, err)
	}
	if _, _, err := p.Log(context.Background(), 21, 500); err == nil || !strings.Contains(err.Error(), "not of run 21") {
		t.Errorf("another run's job: err = %v, want a refusal", err)
	}
	if _, _, err := p.Log(context.Background(), 21, 501); err == nil {
		t.Error("an unknown job: want an error")
	}
}

// A run's artifacts are listed with their size and expiry; an expired one has
// no download link. Without an earlier run on the branch there are no changes,
// and the run says so.
func TestGitHubPipelineGetArtifactsAndNoEarlierRun(t *testing.T) {
	f := newFakeGitHub(t)
	f.handleJSON("/actions/runs/31", map[string]any{"id": 31, "name": "CI", "run_number": 3, "workflow_id": 77, "path": ".github/workflows/ci.yml",
		"status": "completed", "conclusion": "failure", "head_branch": "dev", "head_sha": "s1", "created_at": "2026-10-02T10:00:00Z"})
	f.handleJSON("/actions/runs/31/jobs", map[string]any{"jobs": []any{
		map[string]any{"id": 301, "name": "build", "conclusion": "timed_out", "html_url": "https://gh/job/301"},
		map[string]any{"id": 302, "name": "lint", "conclusion": "failure"},
	}})
	f.handleJSON("/check-runs/301/annotations", []any{map[string]any{"path": ".github", "annotation_level": "failure", "message": " timed out "}})
	f.handleJSON("/check-runs/302/annotations", []any{})
	f.handleJSON("/actions/workflows/77/runs", map[string]any{"workflow_runs": []any{}})
	f.handleJSON("/actions/runs/31/artifacts", map[string]any{"artifacts": []any{
		map[string]any{"id": 1, "name": "report", "size_in_bytes": 2048, "expires_at": "2026-12-01"},
		map[string]any{"id": 2, "name": "old", "expired": true},
	}})
	run, _, err := f.pipeline(t, nil).Get(context.Background(), 31)
	if err != nil {
		t.Fatal(err)
	}
	if run.PipelineFile != ".github/workflows/ci.yml" || len(run.FailedSteps) != 2 || run.FailedSteps[0].WebURL != "https://gh/job/301" ||
		run.FailedSteps[1].WebURL != f.srv.URL+"/acme/app/actions/runs/31/job/302" {
		t.Errorf("failed steps %+v file %q", run.FailedSteps, run.PipelineFile)
	}
	if len(run.Issues) != 1 || run.Issues[0] != "[failure] build: timed out" {
		t.Errorf("issues %v", run.Issues)
	}
	if len(run.Notes) != 1 || !strings.Contains(run.Notes[0], "no earlier run of this workflow on dev") {
		t.Errorf("notes %v", run.Notes)
	}
	if len(run.Artifacts) != 2 || !strings.HasSuffix(run.Artifacts[0].URL, "/actions/runs/31/artifacts/1") ||
		!strings.Contains(run.Artifacts[0].Note, "expires 2026-12-01") || run.Artifacts[1].URL != "" || !strings.Contains(run.Artifacts[1].Note, "expired") {
		t.Errorf("artifacts %+v", run.Artifacts)
	}
}

func TestGitHubPipelineChangesEdgeCases(t *testing.T) {
	ctx := context.Background()
	base := map[string]any{"id": 41, "workflow_id": 77, "path": ".github/workflows/ci.yml", "status": "completed", "conclusion": "success",
		"head_branch": "main", "head_sha": "new", "created_at": "2026-10-02T10:00:00Z"}
	setup := func(prev []any) *fakeGitHub {
		f := newFakeGitHub(t)
		f.handleJSON("/actions/runs/41", base)
		f.handleJSON("/actions/runs/41/jobs", map[string]any{"jobs": []any{}})
		f.handleJSON("/actions/workflows/77/runs", map[string]any{"workflow_runs": prev})
		return f
	}

	// The previous run built the same commit: nothing changed, nothing to say.
	f := setup([]any{map[string]any{"id": 40, "head_sha": "new"}})
	run, _, err := f.pipeline(t, nil).Get(ctx, 41)
	if err != nil || len(run.Changes) != 0 || len(run.Notes) != 0 {
		t.Errorf("same commit: %+v %v", run, err)
	}

	// A comparison that lists fewer commits than it says it has is an error.
	f = setup([]any{map[string]any{"id": 40, "head_sha": "old"}})
	f.handleJSON("/compare/old...new", map[string]any{"total_commits": 3, "commits": []any{}})
	if _, _, err := f.pipeline(t, nil).Get(ctx, 41); err == nil {
		t.Error("an incomplete comparison should fail")
	}

	// No comparison served.
	f = setup([]any{map[string]any{"id": 40, "head_sha": "old"}})
	if _, _, err := f.pipeline(t, nil).Get(ctx, 41); err == nil || !strings.Contains(err.Error(), "comparing old...new") {
		t.Errorf("got %v", err)
	}

	// No previous-run listing, annotations or jobs.
	f = newFakeGitHub(t)
	f.handleJSON("/actions/runs/41", base)
	p := f.pipeline(t, nil)
	if _, _, err := p.Get(ctx, 41); err == nil {
		t.Error("missing jobs should fail")
	}
	f.handleJSON("/actions/runs/41/jobs", map[string]any{"jobs": []any{map[string]any{"id": 1, "name": "j", "conclusion": "failure"}}})
	if _, _, err := p.Get(ctx, 41); err == nil || !strings.Contains(err.Error(), "annotations of job") {
		t.Errorf("annotations: got %v", err)
	}
	f.handleJSON("/check-runs/1/annotations", []any{})
	if _, _, err := p.Get(ctx, 41); err == nil || !strings.Contains(err.Error(), "previous run") {
		t.Errorf("previous run: got %v", err)
	}
}

func TestGitHubPipelineFailuresAndFilters(t *testing.T) {
	ctx := context.Background()
	f := newFakeGitHub(t)
	p := f.pipeline(t, nil)
	if _, _, err := p.Pipelines(ctx); err == nil || !strings.Contains(err.Error(), "reading workflow") {
		t.Errorf("pipelines: got %v", err)
	}
	if _, err := p.List(ctx, PipelineRunFilter{}); err == nil || !strings.Contains(err.Error(), "listing runs of workflow") {
		t.Errorf("list: got %v", err)
	}
	if _, _, err := p.Get(ctx, 99); err == nil {
		t.Error("get of an unknown run: want an error")
	}
	if _, _, err := p.Steps(ctx, 99); err == nil {
		t.Error("steps of an unknown run: want an error")
	}

	// Status and result both given: the result goes to GitHub, the status
	// narrows what comes back; actor and event are passed through.
	f.HandleFunc("/api/v3/repos/acme/app/actions/workflows/ci.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("status") != "success" || q.Get("actor") != "jane" {
			t.Errorf("query %v", q)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []any{
			map[string]any{"id": 1, "status": "completed", "conclusion": "success"},
			map[string]any{"id": 2, "status": "in_progress"},
		}})
	})
	runs, err := p.List(ctx, PipelineRunFilter{Result: "success", Status: "completed", RequestedFor: "jane"})
	if err != nil || len(runs) != 1 || runs[0].ID != 1 {
		t.Errorf("runs %+v %v", runs, err)
	}
}

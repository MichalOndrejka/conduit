package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func pipelineSrc(orgURL string, cfg map[string]string) *models.SourceDefinition {
	merged := map[string]string{
		"Provider":     "api",
		"Platform":     "ado",
		"AdoOrg":       orgURL,
		"AdoProject":   "proj",
		"Url":          orgURL + "/proj",
		"DefinitionId": "12",
	}
	for k, v := range cfg {
		merged[k] = v
	}
	return &models.SourceDefinition{ID: "src-1", Name: "CI", Type: models.SourcePipelineRun, Config: merged}
}

func build(id int, number, result, branch string) map[string]any {
	return map[string]any{
		"id": id, "buildNumber": number, "status": "completed", "result": result,
		"reason": "individualCI", "sourceBranch": branch, "sourceVersion": fmt.Sprintf("sha%d", id),
		"startTime": "2026-10-14T08:00:00Z", "finishTime": "2026-10-14T08:10:30Z",
		"definition":   map[string]any{"id": 12, "name": "CI"},
		"project":      map[string]any{"name": "proj"},
		"repository":   map[string]any{"name": "api", "type": "TfsGit"},
		"requestedFor": map[string]any{"displayName": "Jane", "uniqueName": "jane@example.com"},
		"triggerInfo":  map[string]any{"ci.message": "Fix parser"},
		"_links":       map[string]any{"web": map[string]any{"href": fmt.Sprintf("https://ado.example/proj/_build/results?buildId=%d", id)}},
	}
}

// pipelineStub fakes the ADO build and test APIs for one definition: build 3
// failed (a failed task and a job that failed without a failed task), build 4
// succeeded cleanly (only a warning), build 2 succeeded after "Rerun failed
// jobs" — attempt 1's Test task failed, a test failed in attempt 1's test run
// and another passed only on an in-run retry — and build 5 is still running.
type pipelineStub struct {
	mu       sync.Mutex
	requests []string
	failLog  int // HTTP status to return for log requests, 0 = serve them
	// exactPath makes definitions?path= match only that folder, not its
	// subfolders (the API doesn't document which it does).
	exactPath bool
}

// stubDefinitions are the project's pipelines the definitions API serves.
var stubDefinitions = []struct {
	id   int
	path string
}{{12, `\Release`}, {30, `\ReleaseNotes`}, {31, `\`}, {14, `\Release\Services\Api`}, {40, `\Other`}}

// stubFolders are the project's pipeline folders.
var stubFolders = []string{`\`, `\Other`, `\Release`, `\Release\Services`, `\Release\Services\Api`, `\ReleaseNotes`}

func (p *pipelineStub) count(prefix string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, r := range p.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

func (p *pipelineStub) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.requests = append(p.requests, r.URL.String())
		failLog := p.failLog
		p.mu.Unlock()
		q := r.URL.Query()
		path := strings.TrimPrefix(r.URL.Path, "/proj/_apis/")
		switch {
		case path == "build/definitions":
			// Like Azure DevOps: the path filter is a prefix match (so \Release
			// also matches \ReleaseNotes) unless exactPath, one definition per
			// page, and a continuation token without queryOrder is rejected.
			folder, byIDs := q.Get("path"), q.Get("definitionIds")
			if folder == "" && byIDs == "" {
				t.Errorf("definitions listed without a path or definitionIds filter: %s", r.URL)
			}
			if q.Get("continuationToken") != "" && q.Get("queryOrder") == "" {
				http.Error(w, "ContinuationToken timestamp query order is ambiguous", http.StatusBadRequest)
				return
			}
			p.mu.Lock()
			exact := p.exactPath
			p.mu.Unlock()
			var match []map[string]any
			for _, d := range stubDefinitions {
				lp, lf := strings.ToLower(d.path), strings.ToLower(folder)
				if byIDs != "" && slices.Contains(strings.Split(byIDs, ","), strconv.Itoa(d.id)) ||
					folder != "" && (lp == lf || (!exact && strings.HasPrefix(lp, lf))) {
					match = append(match, map[string]any{"id": d.id, "name": fmt.Sprintf("P%d", d.id), "path": d.path})
				}
			}
			at, _ := strconv.Atoi(q.Get("continuationToken"))
			if at+1 < len(match) {
				w.Header().Set("x-ms-continuationtoken", strconv.Itoa(at+1))
			}
			writeJSON(w, map[string]any{"value": match[min(at, len(match)):min(at+1, len(match))]})
		case strings.HasPrefix(path, "build/folders/"):
			if !strings.Contains(q.Get("api-version"), "preview") {
				t.Errorf("folders api-version = %q, want a preview version", q.Get("api-version"))
			}
			folder := strings.ToLower(strings.TrimPrefix(path, "build/folders/"))
			var out []any
			for _, f := range stubFolders {
				if strings.HasPrefix(strings.ToLower(f), folder) {
					out = append(out, map[string]any{"path": f})
				}
			}
			writeJSON(w, map[string]any{"value": out})
		case path == "build/builds":
			writeJSON(w, map[string]any{"value": []any{build(3, "20261014.3", "failed", "refs/heads/main"),
				build(4, "20261014.4", "succeeded", "refs/heads/main")}})
		case path == "build/builds/2":
			writeJSON(w, build(2, "20261014.2", "succeeded", "refs/heads/main"))
		case path == "build/builds/3":
			b := build(3, "20261014.3", "failed", "refs/heads/main")
			b["definition"] = map[string]any{"id": 12, "name": "CI", "revision": 7}
			b["templateParameters"] = map[string]any{"env": "prod", "regions": []any{"eu", "us"}}
			b["parameters"] = `{"system.debug":"true"}`
			writeJSON(w, b)
		case path == "build/definitions/12":
			writeJSON(w, map[string]any{"process": map[string]any{"yamlFilename": "ci/azure-pipelines.yml"},
				"variables": map[string]any{"Config": map[string]any{"value": "Release"}, "ApiKey": map[string]any{"isSecret": true}}})
		case path == "build/builds/3/workitems":
			writeJSON(w, map[string]any{"value": []any{map[string]any{"id": "101", "url": "https://ado.example/_apis/wit/workItems/101"}}})
		case strings.HasPrefix(path, "build/builds/") && strings.HasSuffix(path, "/workitems"):
			writeJSON(w, map[string]any{"value": []any{}})
		case path == "build/builds/4":
			writeJSON(w, build(4, "20261014.4", "succeeded", "refs/heads/main"))
		case path == "build/builds/5":
			running := build(5, "20261014.5", "", "refs/heads/main")
			running["status"], running["finishTime"] = "inProgress", ""
			writeJSON(w, running)
		case path == "build/builds/5/timeline":
			writeJSON(w, map[string]any{"records": []any{}})
		case path == "build/builds/3/changes":
			writeJSON(w, map[string]any{"value": []any{
				map[string]any{"id": "abc1234def", "message": "Break the parser\n\nlonger body", "author": map[string]any{"displayName": "Jane"}, "timestamp": "2026-10-14T07:50:00Z"},
				map[string]any{"id": "0123456789", "message": "Bump version", "author": map[string]any{"displayName": "Bot"}},
			}})
		case strings.HasPrefix(path, "build/builds/") && strings.HasSuffix(path, "/changes"):
			writeJSON(w, map[string]any{"value": []any{}})
		case path == "build/builds/3/artifacts":
			writeJSON(w, map[string]any{"value": []any{map[string]any{"name": "drop", "resource": map[string]any{
				"type": "PipelineArtifact", "downloadUrl": "https://ado.example/drop.zip",
				"properties": map[string]any{"artifactsize": "9019431321"}}}}})
		case strings.HasSuffix(path, "/artifacts"):
			writeJSON(w, map[string]any{"value": []any{}})
		case path == "test/Runs/100/attachments":
			writeJSON(w, map[string]any{"value": []any{map[string]any{"fileName": "coverage.xml", "attachmentType": "CodeCoverage",
				"size": 2048, "url": "https://ado.example/_apis/test/Runs/100/Attachments/1"}}})
		case path == "test/Runs/100/Results/7/attachments":
			if !strings.HasSuffix(q.Get("api-version"), "-preview.1") {
				t.Errorf("test attachments api-version = %q, want a preview version", q.Get("api-version"))
			}
			writeJSON(w, map[string]any{"value": []any{map[string]any{"fileName": "screenshot.png", "comment": "at failure",
				"size": 123456, "createdDate": "2026-10-14T08:01:00Z", "url": "https://ado.example/_apis/test/Runs/100/Results/7/Attachments/2"}}})
		case path == "test/Runs/200/attachments":
			http.NotFound(w, r) // an older server without the API
		case strings.HasSuffix(path, "/attachments"):
			writeJSON(w, map[string]any{"value": []any{}})
		case path == "build/builds/4/timeline":
			writeJSON(w, map[string]any{"id": "tl-4", "records": []any{
				map[string]any{"id": "y1", "type": "Task", "name": "Lint", "result": "succeededWithIssues", "log": map[string]any{"id": 2},
					"issues": []any{map[string]any{"type": "warning", "message": "deprecated API"}}},
			}})
		case path == "build/builds/2/timeline":
			writeJSON(w, map[string]any{"id": "tl-2", "records": []any{
				map[string]any{"id": "s1", "type": "Stage", "name": "Build", "result": "succeeded", "order": 1, "attempt": 1},
				map[string]any{"id": "p1", "parentId": "s1", "type": "Phase", "name": "Linux", "result": "succeeded", "order": 1, "attempt": 2},
				map[string]any{"id": "j1", "parentId": "p1", "type": "Job", "name": "Linux", "result": "succeeded", "order": 1, "attempt": 2,
					"startTime": "2026-10-14T08:30:00Z", "finishTime": "2026-10-14T08:40:00Z",
					"log": map[string]any{"id": 30}, "previousAttempts": []any{map[string]any{"attempt": 1, "timelineId": "tl-2a1", "recordId": "j1"}}},
				map[string]any{"id": "t1", "parentId": "j1", "type": "Task", "name": "Test", "result": "succeeded", "order": 1, "attempt": 2, "log": map[string]any{"id": 31}},
			}})
		case path == "build/builds/2/timeline/tl-2a1":
			// The previous attempt's timeline holds only the rerun job.
			writeJSON(w, map[string]any{"id": "tl-2a1", "records": []any{
				map[string]any{"id": "j1", "parentId": "p1", "type": "Job", "name": "Linux", "result": "failed", "order": 1, "attempt": 1,
					"startTime": "2026-10-14T08:00:00Z", "finishTime": "2026-10-14T08:10:00Z", "log": map[string]any{"id": 20}},
				map[string]any{"id": "t1", "parentId": "j1", "type": "Task", "name": "Test", "result": "failed", "order": 1, "attempt": 1, "log": map[string]any{"id": 21},
					"issues": []any{map[string]any{"type": "error", "message": "connection reset"}}},
			}})
		case path == "build/builds/3/timeline":
			writeJSON(w, map[string]any{"records": []any{
				map[string]any{"id": "s1", "type": "Stage", "name": "Build", "result": "failed", "order": 1},
				map[string]any{"id": "p1", "parentId": "s1", "type": "Phase", "name": "Linux", "result": "failed", "order": 1},
				map[string]any{"id": "j1", "parentId": "p1", "type": "Job", "name": "Linux", "result": "failed", "order": 1, "log": map[string]any{"id": 3}},
				map[string]any{"id": "t0", "parentId": "j1", "type": "Task", "name": "Checkout", "result": "succeeded", "order": 1, "log": map[string]any{"id": 4}},
				map[string]any{"id": "t1", "parentId": "j1", "type": "Task", "name": "Compile", "result": "failed", "order": 2, "log": map[string]any{"id": 5},
					"issues": []any{map[string]any{"type": "error", "message": "CS1002: ; expected"}}},
				map[string]any{"id": "j2", "parentId": "p1", "type": "Job", "name": "Windows", "result": "failed", "order": 2, "log": map[string]any{"id": 7},
					"issues": []any{map[string]any{"type": "error", "message": "The job exceeded the maximum time"}}},
				map[string]any{"id": "t3", "parentId": "j2", "type": "Task", "name": "Test", "result": "succeeded", "order": 1, "log": map[string]any{"id": 8}},
			}})
		case strings.HasPrefix(path, "build/builds/3/logs/"):
			if failLog != 0 {
				http.Error(w, "gone", failLog)
				return
			}
			switch strings.TrimPrefix(path, "build/builds/3/logs/") {
			case "5":
				fmt.Fprint(w, bom+"2026-10-14T08:00:00.1234567Z \x1b[31merror CS1002: ; expected\x1b[0m\r\n2026-10-14T08:00:01.0000000Z Build FAILED.\r\n")
			default:
				t.Errorf("unexpected log request %s", path)
				http.NotFound(w, r)
			}
		case path == "test/runs":
			switch q.Get("buildUri") {
			case "vstfs:///Build/Build/3":
				// No runStatistics: passed results must be checked for retries too.
				writeJSON(w, map[string]any{"value": []any{map[string]any{"id": 100, "name": "Unit tests"}}})
			case "vstfs:///Build/Build/2":
				writeJSON(w, map[string]any{"value": []any{
					map[string]any{"id": 200, "name": "VSTest_TestResults_1", "pipelineReference": map[string]any{
						"stageReference": map[string]any{"stageName": "Build", "attempt": 1},
						"jobReference":   map[string]any{"jobName": "Linux", "attempt": 1}}, "runStatistics": []any{
						map[string]any{"outcome": "Failed", "count": 1}, map[string]any{"outcome": "Passed", "count": 5}}},
					map[string]any{"id": 201, "name": "VSTest_TestResults_2", "completedDate": "2026-10-14T08:35:00Z", "runStatistics": []any{
						map[string]any{"outcome": "Passed", "count": 6},
						map[string]any{"outcome": "Passed", "count": 1, "resultMetadata": "rerun"}}},
				}})
			case "vstfs:///Build/Build/5": // running: nothing published yet
				writeJSON(w, map[string]any{"value": []any{}})
			default:
				t.Errorf("test runs requested for %s", q.Get("buildUri"))
				writeJSON(w, map[string]any{"value": []any{}})
			}
		case path == "test/Runs/100/results":
			if !q.Has("outcomes") { // tests mode: every outcome
				writeJSON(w, map[string]any{"value": []any{
					map[string]any{"id": 7, "automatedTestName": "Parser.Tests.ParsesEmpty", "outcome": "Failed", "errorMessage": "Expected 0 but was 1"},
					map[string]any{"id": 8, "automatedTestName": "Parser.Tests.Stable", "outcome": "Passed", "durationInMs": 20},
				}})
				return
			}
			if q.Get("outcomes") == "Passed" {
				writeJSON(w, map[string]any{"value": []any{map[string]any{"id": 8, "automatedTestName": "Parser.Tests.Stable", "outcome": "Passed"}}})
				return
			}
			writeJSON(w, map[string]any{"value": []any{map[string]any{
				"id": 7, "automatedTestName": "Parser.Tests.ParsesEmpty", "automatedTestStorage": "parser.tests.dll",
				"outcome": "Failed", "durationInMs": 1500, "errorMessage": "Expected 0 but was 1",
				"stackTrace": "at Parser.Tests.ParsesEmpty() in ParserTests.cs:line 42",
			}}})
		case path == "test/Runs/200/results":
			if q.Get("outcomes") == "Passed" {
				t.Errorf("run 200 has no retried results; passed results must not be fetched")
			}
			writeJSON(w, map[string]any{"value": []any{map[string]any{
				"id": 9, "automatedTestName": "Api.Tests.Upload", "outcome": "Failed", "errorMessage": "socket closed",
			}}})
		case path == "test/Runs/201/results":
			if q.Get("outcomes") != "Passed" {
				t.Errorf("run 201's statistics show no failure; failed results must not be fetched")
			}
			writeJSON(w, map[string]any{"value": []any{
				map[string]any{"id": 10, "automatedTestName": "Api.Tests.Download", "outcome": "Passed"},
				map[string]any{"id": 11, "automatedTestName": "Api.Tests.Retry", "outcome": "Passed", "resultGroupType": "rerun",
					"subResults": []any{
						map[string]any{"id": 1, "displayName": "Attempt 1", "outcome": "Failed", "errorMessage": "timeout waiting for lock", "stackTrace": "at Lock.Wait()"},
						map[string]any{"id": 2, "displayName": "Attempt 2", "outcome": "Passed"},
					}},
			}})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// adoPipeline serves stub and returns a provider for the pipeline-run source
// (a fresh server URL, so cache entries never leak between tests).
func adoPipeline(t *testing.T, stub *pipelineStub, cfg map[string]string) *PipelineProvider {
	t.Helper()
	srv := httptest.NewServer(stub.handler(t))
	t.Cleanup(srv.Close)
	p, err := PipelineProviderFor(pipelineSrc(srv.URL, cfg), fakeSecrets{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAdoPipelineList(t *testing.T) {
	stub := &pipelineStub{}
	p := adoPipeline(t, stub, nil)
	runs, err := p.List(context.Background(), PipelineRunFilter{Result: "failed", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != 3 || runs[0].Result != "failed" || runs[0].Duration != "10m30s" ||
		runs[0].RequestedFor != "Jane <jane@example.com>" || runs[0].WebURL != "https://ado.example/proj/_build/results?buildId=3" {
		t.Fatalf("runs = %+v", runs)
	}
	req := stub.requests[0]
	for _, want := range []string{"definitions=12", "%24top=5", "resultFilter=failed", "branchName=refs%2Fheads%2Fmain", "queryOrder=queueTimeDescending"} {
		if !strings.Contains(req, want) {
			t.Errorf("list request %s lacks %s", req, want)
		}
	}

	// The source's Runs field sets the default; a request's top wins, capped.
	p = adoPipeline(t, stub, map[string]string{"Runs": "12"})
	stub.requests = nil
	_, _ = p.List(context.Background(), PipelineRunFilter{})
	_, _ = p.List(context.Background(), PipelineRunFilter{Top: 500})
	if !strings.Contains(stub.requests[0], "%24top=12") || !strings.Contains(stub.requests[1], "%24top=100") {
		t.Errorf("tops = %v", stub.requests)
	}
}

func TestAdoPipelineGetFailedRun(t *testing.T) {
	stub := &pipelineStub{}
	p := adoPipeline(t, stub, nil)
	run, cached, err := p.Get(context.Background(), 3)
	if err != nil || cached {
		t.Fatalf("err %v cached %v", err, cached)
	}
	if got := strings.Join(run.Issues, "\n"); got != "[error] Build > Linux > Compile: CS1002: ; expected\n"+
		"[error] Build > Windows: The job exceeded the maximum time" {
		t.Errorf("issues:\n%s", got)
	}
	if len(run.FailedSteps) != 2 || run.FailedSteps[0].Path != "Build > Linux > Compile" || run.FailedSteps[0].LogID != 5 ||
		run.FailedSteps[1].Path != "Build > Windows" || run.FailedSteps[1].LogID != 7 || run.FailedSteps[0].Attempt != 1 {
		t.Errorf("steps = %+v", run.FailedSteps)
	}
	if !strings.Contains(run.FailedSteps[0].WebURL, "view=logs&j=j1&t=t1") || strings.Contains(run.FailedSteps[1].WebURL, "&t=") {
		t.Errorf("step links = %s, %s", run.FailedSteps[0].WebURL, run.FailedSteps[1].WebURL)
	}
	if strings.Join(run.FailedStages, ",") != "Build" || strings.Join(run.FailedJobs, ",") != "Linux,Windows" {
		t.Errorf("failed stages %v jobs %v", run.FailedStages, run.FailedJobs)
	}
	if len(run.Tests) != 1 {
		t.Fatalf("tests = %+v", run.Tests)
	}
	tst := run.Tests[0]
	if tst.Name != "Parser.Tests.ParsesEmpty" || tst.Flaky || tst.Attempt != 1 || tst.Duration != "1.5s" ||
		tst.StackTrace == "" || len(tst.Attachments) != 0 || !strings.Contains(tst.WebURL, "runId=100&resultId=7") {
		t.Errorf("test = %+v", tst)
	}
	// A failed test's attachments are read only when asked for (a page of
	// tests), once: the second time they come from the cache.
	if n := stub.count("/proj/_apis/test/Runs/100/Results/"); n != 0 {
		t.Errorf("get read %d test result attachment listings, want none", n)
	}
	for range 2 {
		paged, notes, err := p.TestAttachments(context.Background(), 3, run.Tests)
		if err != nil || len(notes) != 0 || len(paged[0].Attachments) != 1 || paged[0].Attachments[0].Size != "120.6 KB" {
			t.Fatalf("attachments = %+v, notes %v, err %v", paged, notes, err)
		}
		if len(run.Tests[0].Attachments) != 0 {
			t.Fatal("TestAttachments changed the cached run's tests")
		}
	}
	if n := stub.count("/proj/_apis/test/Runs/100/Results/7/attachments"); n != 1 {
		t.Errorf("result attachments read %d times, want 1", n)
	}
	if len(run.TestRunAttachments) != 1 || run.TestRunAttachments[0].Files[0].Name != "coverage.xml" {
		t.Errorf("test run attachments = %+v", run.TestRunAttachments)
	}
	if len(run.Changes) != 2 || run.Changes[0].Message != "Break the parser" {
		t.Errorf("changes = %+v", run.Changes)
	}
	if len(run.Artifacts) != 1 || run.Artifacts[0].Size != "8.4 GB" {
		t.Errorf("artifacts = %+v", run.Artifacts)
	}
	if n := stub.count("/proj/_apis/build/builds/3/logs"); n != 0 {
		t.Errorf("get read %d logs; logs are read only by log mode", n)
	}
}

// A run that went green after "Rerun failed jobs" still shows attempt 1's
// failed step and test, and a test that passed only on an in-run retry.
func TestAdoPipelineGetRerunRun(t *testing.T) {
	run, _, err := adoPipeline(t, &pipelineStub{}, nil).Get(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if run.Attempts != 2 || len(run.FailedSteps) != 1 || run.FailedSteps[0].Attempt != 1 ||
		run.FailedSteps[0].Path != "Build > Linux > Test" || run.FailedSteps[0].LogID != 21 {
		t.Fatalf("attempts %d steps %+v", run.Attempts, run.FailedSteps)
	}
	if len(run.Issues) != 1 || run.Issues[0] != "[error] Build > Linux > Test (attempt 1): connection reset" {
		t.Errorf("issues = %v", run.Issues)
	}
	if len(run.Tests) != 2 {
		t.Fatalf("tests = %+v", run.Tests)
	}
	upload, retry := run.Tests[0], run.Tests[1]
	if upload.Name != "Api.Tests.Upload" || upload.Flaky || upload.Attempt != 1 || upload.Job != "Build > Linux" {
		t.Errorf("attempt-1 test = %+v", upload)
	}
	// Placed by time: run 201 completed inside attempt 2's job.
	if retry.Name != "Api.Tests.Retry" || !retry.Flaky || retry.Attempt != 2 || len(retry.SubResults) != 2 ||
		retry.SubResults[0].ErrorMessage != "timeout waiting for lock" {
		t.Errorf("flaky test = %+v", retry)
	}
	if strings.Join(run.Notes, "") != "(attachments couldn't be listed: the server answered HTTP 404)" {
		t.Errorf("notes = %v", run.Notes)
	}
}

// A green build with one attempt costs its summary, timeline, changes and
// artifacts — its test runs aren't read.
func TestAdoPipelineGreenRunSkipsTests(t *testing.T) {
	stub := &pipelineStub{}
	run, _, err := adoPipeline(t, stub, nil).Get(context.Background(), 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Issues) != 1 || len(run.FailedSteps) != 0 || len(run.Tests) != 0 {
		t.Errorf("run = %+v", run)
	}
	if n := stub.count("/proj/_apis/test/"); n != 0 {
		t.Errorf("%d test API calls for a clean green build", n)
	}
}

// A completed run's details and logs come from the cache after the first
// read; only the run's current state is asked again. A run still in
// progress is never cached.
func TestPipelineCacheServesCompletedRuns(t *testing.T) {
	stub := &pipelineStub{}
	p := adoPipeline(t, stub, nil)
	ctx := context.Background()
	if _, cached, _ := p.Get(ctx, 3); cached {
		t.Fatal("first read cached")
	}
	before := len(stub.requests)
	run, cached, err := p.Get(ctx, 3)
	if err != nil || !cached || run.ID != 3 {
		t.Fatalf("second read: cached %v err %v", cached, err)
	}
	// Within runStateTTL the run's state is kept too: nothing is asked.
	if got := stub.requests[before:]; len(got) != 0 {
		t.Errorf("second read requested %v, want nothing", got)
	}
	// Once that expires only the run itself is asked again (to see a rerun).
	expireShortCache()
	before = len(stub.requests)
	if _, cached, _ := p.Get(ctx, 3); !cached {
		t.Error("details re-read after the state expired")
	}
	if got := stub.requests[before:]; len(got) != 1 || !strings.HasPrefix(got[0], "/proj/_apis/build/builds/3?") {
		t.Errorf("read after expiry requested %v, want only the run itself", got)
	}

	text, cached, err := p.Log(ctx, 3, 5)
	if err != nil || cached || text != "error CS1002: ; expected\nBuild FAILED." {
		t.Fatalf("log = %q cached %v err %v", text, cached, err)
	}
	if _, cached, _ = p.Log(ctx, 3, 5); !cached || stub.count("/proj/_apis/build/builds/3/logs/5") != 1 {
		t.Errorf("log re-read: cached %v, %d log requests", cached, stub.count("/proj/_apis/build/builds/3/logs/5"))
	}

	// A running build's details are kept for liveRunTTL: polling it asks only
	// for its state, then everything again once that expires.
	for i, want := range []bool{false, true} {
		if _, cached, err := p.Get(ctx, 5); err != nil || cached != want {
			t.Fatalf("running build read %d: cached %v err %v", i+1, cached, err)
		}
	}
	if n, s := stub.count("/proj/_apis/build/builds/5/timeline"), stub.count("/proj/_apis/build/builds/5?"); n != 1 || s != 2 {
		t.Errorf("running build: %d timeline reads (want 1), %d state reads (want 2)", n, s)
	}
	expireShortCache()
	if _, cached, _ := p.Get(ctx, 5); cached || stub.count("/proj/_apis/build/builds/5/timeline") != 2 {
		t.Error("running build details not read again after liveRunTTL")
	}
}

// expireShortCache ages every short-lived answer past its expiry.
func expireShortCache() {
	shortCache.mu.Lock()
	defer shortCache.mu.Unlock()
	for k, e := range shortCache.items {
		e.expires = time.Now().Add(-time.Second)
		shortCache.items[k] = e
	}
}

func TestAdoPipelineLogErrors(t *testing.T) {
	_, _, err := adoPipeline(t, &pipelineStub{failLog: http.StatusNotFound}, nil).Log(context.Background(), 3, 5)
	if err == nil || !strings.Contains(err.Error(), "log 5 of run 3") {
		t.Errorf("err = %v", err)
	}
}

func TestPipelineProviderForErrors(t *testing.T) {
	for name, src := range map[string]*models.SourceDefinition{
		"no definition": pipelineSrc("https://ado.example/org", map[string]string{"DefinitionId": ""}),
		"not pipeline":  {Name: "Code", Type: models.SourceCodeRepo, Config: map[string]string{"Provider": "api"}},
		"no workflow":   {Name: "GH", Type: models.SourcePipelineRun, Config: map[string]string{"Provider": "github", "GitHubOwner": "a", "GitHubRepo": "b"}},
	} {
		if _, err := PipelineProviderFor(src, fakeSecrets{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// Only runs of a pipeline that an enabled Pipeline Run source names can be
// read, by link or by id, even where a source's credentials reach others.
func TestResolvePipelineRunURL(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		build := func(id, def int, path string) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "status": "completed", "finishTime": "2026-10-14T08:00:00Z",
				"definition": map[string]any{"id": def, "path": path}})
		}
		switch r.URL.Path {
		case "/org/proj/_apis/build/builds/42":
			build(42, 12, `\`)
		case "/org/proj/_apis/build/builds/43":
			build(43, 13, `\Release\Services`)
		case "/org/proj/_apis/build/builds/44":
			build(44, 14, `\Secret`)
		case "/org/proj/_apis/build/builds/45":
			build(45, 15, "") // a server that doesn't say the folder
		case "/org/proj/_apis/build/definitions":
			_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{map[string]any{"id": 15, "name": "D", "path": `\Release\Sub`}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	src := func(id, typ string, disabled bool, cfg map[string]string) models.SourceDefinition {
		s := *pipelineSrc(srv.URL+"/org", cfg)
		s.ID, s.Name, s.Type, s.Disabled = id, id, typ, disabled
		return s
	}
	folder := map[string]string{"DefinitionId": "", "PipelineFolder": `\Release`}
	all := []models.SourceDefinition{
		src("code", models.SourceCodeRepo, false, nil),
		src("off", models.SourcePipelineRun, true, map[string]string{"DefinitionId": "14"}),
		src("broken", models.SourcePipelineRun, false, map[string]string{"DefinitionId": "x"}),
		src("ci", models.SourcePipelineRun, false, nil),
		src("release", models.SourcePipelineRun, false, folder),
	}
	link := func(id int) string {
		return fmt.Sprintf("%s/org/proj/_build/results?buildId=%d&view=logs", srv.URL, id)
	}
	for id, want := range map[int]string{42: "ci", 43: "release", 45: "release"} {
		r, err := ResolvePipelineRunURL(ctx, link(id), all, fakeSecrets{})
		if err != nil || r.RunID != int64(id) || r.Source.ID != want {
			t.Errorf("run %d: %+v %v, want it from %s", id, r, err, want)
		}
	}
	working := append(slices.Clone(all[:2]), all[3:]...)
	if _, err := ResolvePipelineRunURL(ctx, link(44), working, fakeSecrets{}); err == nil || !strings.Contains(err.Error(), "no enabled Pipeline Run source covers") {
		t.Errorf("a pipeline no enabled source names: %v", err)
	}
	if _, err := ResolvePipelineRunURL(ctx, link(44), all, fakeSecrets{}); err == nil || !strings.Contains(err.Error(), `source "broken"`) {
		t.Errorf("a failing source should be named when no other covers the run: %v", err)
	}

	// The same run by id, through each source; it is cached by now.
	ci, err := PipelineProviderFor(&all[3], fakeSecrets{})
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func() error{
		"get":   func() error { _, _, err := ci.Get(ctx, 43); return err },
		"steps": func() error { _, _, err := ci.Steps(ctx, 43); return err },
		"tests": func() error { _, _, err := ci.Tests(ctx, 43); return err },
		"log":   func() error { _, _, err := ci.Log(ctx, 43, 1); return err },
		"files": func() error { _, _, err := ci.TestAttachments(ctx, 43, nil); return err },
	} {
		if err := read(); !errors.Is(err, ErrRunNotCovered) {
			t.Errorf("%s of another source's run: %v, want ErrRunNotCovered", name, err)
		}
	}
	for _, bad := range []string{srv.URL + "/org/proj/_build/results", "https://other.example/org/proj/_build/results?buildId=42",
		srv.URL + "/org/else/_build/results?buildId=42", "https://github.com/acme/app/pull/3", "not a url"} {
		if _, err := ResolvePipelineRunURL(ctx, bad, working, fakeSecrets{}); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}

func TestResolvePipelineRunURL_GitHubWorkflows(t *testing.T) {
	ctx := context.Background()
	f := newFakeGitHub(t)
	f.handleJSON("/actions/runs/1", map[string]any{"id": 1, "workflow_id": 77, "status": "completed", "path": ".github/workflows/ci.yml@main"})
	f.handleJSON("/actions/runs/2", map[string]any{"id": 2, "workflow_id": 78, "status": "completed", "path": ".github/workflows/deploy.yml"})
	f.handleJSON("/actions/runs/3", map[string]any{"id": 3, "workflow_id": 77, "status": "completed"}) // no file given
	f.handleJSON("/actions/workflows/ci.yml", map[string]any{"id": 77, "path": ".github/workflows/ci.yml"})
	resolve := func(run int, workflow string) error {
		all := []models.SourceDefinition{{ID: "gh", Type: models.SourcePipelineRun, Config: map[string]string{
			"Provider": "github", "GitHubUrl": f.srv.URL, "GitHubOwner": "acme", "GitHubRepo": "app", "Workflow": workflow}}}
		_, err := ResolvePipelineRunURL(ctx, fmt.Sprintf("%s/acme/app/actions/runs/%d/job/1", f.srv.URL, run), all, fakeSecrets{})
		return err
	}
	for _, c := range []struct {
		run      int
		workflow string
		wantOK   bool
	}{{1, "ci.yml", true}, {1, "77", true}, {2, "ci.yml", false}, {2, "ci.yml, 78", true}, {3, "ci.yml", true}, {3, "deploy.yml", false}} {
		if err := resolve(c.run, c.workflow); (err == nil) != c.wantOK {
			t.Errorf("run %d through workflows %q: %v, want ok=%v", c.run, c.workflow, err, c.wantOK)
		}
	}
}

func TestCleanLogText(t *testing.T) {
	in := bom + "2026-10-14T08:00:00.1234567Z \x1b[31merror\x1b[0m\r\n" +
		"2026-10-14T08:00:01Z next line\r\n" +
		"no timestamp here\r\n\r\n"
	want := "error\nnext line\nno timestamp here"
	if got := cleanLogText(in); got != want {
		t.Errorf("cleanLogText = %q, want %q", got, want)
	}
}

func TestTestRunAttemptUnknownOutsideEveryJob(t *testing.T) {
	jobs := []jobExecution{{name: "Linux", path: "Build > Linux", attempt: 1,
		start: parseTime("2026-10-14T08:00:00Z"), finish: parseTime("2026-10-14T08:10:00Z")}}
	if a, job := testRunAttempt(adoTestRun{ID: 1, CompletedDate: "2026-10-14T12:00:00Z"}, jobs, 2); a != 0 || job != "" {
		t.Errorf("a run outside every job = attempt %d %q, want unknown", a, job)
	}
	if a, _ := testRunAttempt(adoTestRun{}, nil, 1); a != 1 {
		t.Errorf("a single-attempt run's tests are attempt 1, got %d", a)
	}
}

func TestLRUCacheEvictsLeastRecentlyUsed(t *testing.T) {
	c := newLRUCache(10)
	c.put("a", 1, 4)
	c.put("b", 2, 4)
	c.get("a") // a is now the most recent
	c.put("c", 3, 4)
	if _, ok := c.get("b"); ok {
		t.Error("b should have been evicted")
	}
	if _, ok := c.get("a"); !ok {
		t.Error("a was used recently and should be kept")
	}
	c.put("huge", 4, 11)
	if _, ok := c.get("huge"); ok {
		t.Error("a value larger than the cache must not be kept")
	}
}

// bom is the UTF-8 byte order mark ADO puts before a log's first line.
const bom = string(rune(0xFEFF))

// More definitions than one builds call takes are listed in batches, and
// the batches' runs merged newest first and cut to the requested number.
func TestAdoPipelineListBatchesDefinitions(t *testing.T) {
	stub := &pipelineStub{}
	ids := make([]string, adoDefinitionsPerListing+50)
	for i := range ids {
		ids[i] = strconv.Itoa(i + 1)
	}
	p := adoPipeline(t, stub, map[string]string{"DefinitionId": strings.Join(ids, ",")})
	runs, err := p.List(context.Background(), PipelineRunFilter{Top: 3})
	if err != nil {
		t.Fatal(err)
	}
	if n := stub.count("/proj/_apis/build/builds?"); n != 2 {
		t.Fatalf("builds calls = %d, want 2: %v", n, stub.requests)
	}
	if !strings.Contains(stub.requests[1], fmt.Sprintf("definitions=%d%%2C", adoDefinitionsPerListing+1)) ||
		strings.Contains(stub.requests[1], "definitions=1%2C") {
		t.Errorf("second batch = %s", stub.requests[1])
	}
	// The stub answers builds 3 and 4 to each call: merged by queue time (equal
	// here, so newest id first) and cut to 3.
	if len(runs) != 3 || runs[0].ID != 4 || runs[2].ID != 3 {
		t.Errorf("runs = %+v", runs)
	}
}

func TestAdoPipelineListSeveralDefinitions(t *testing.T) {
	stub := &pipelineStub{}
	p := adoPipeline(t, stub, map[string]string{"DefinitionId": " 12, 14 ,,12"})
	if _, err := p.List(context.Background(), PipelineRunFilter{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stub.requests[0], "definitions=12%2C14&") {
		t.Errorf("list request %s doesn't name definitions 12,14", stub.requests[0])
	}
}

// A folder source lists the runs of every pipeline in the folder and its
// subfolders. Azure DevOps filters by folder (the project's pipelines are
// never all listed), every page is read with a queryOrder, and a folder
// whose name only starts the same (\ReleaseNotes) isn't included — whether
// the server's path filter takes in subfolders or not.
func TestAdoPipelineListFolder(t *testing.T) {
	for _, exact := range []bool{false, true} {
		stub := &pipelineStub{exactPath: exact}
		p := adoPipeline(t, stub, map[string]string{"DefinitionId": "", "PipelineFolder": "Release/"})
		runs, err := p.List(context.Background(), PipelineRunFilter{})
		if err != nil {
			t.Fatalf("exact=%v: %v", exact, err)
		}
		if len(runs) != 2 {
			t.Fatalf("exact=%v: runs = %d", exact, len(runs))
		}
		if last := stub.requests[len(stub.requests)-1]; !strings.Contains(last, "definitions=12%2C14&") {
			t.Errorf("exact=%v: list request %s should name definitions 12,14", exact, last)
		}
		// A recursive filter answers in one listing (two pages here); an exact
		// one needs the subfolders, each listed.
		folders := stub.count("/proj/_apis/build/folders/")
		if !exact && folders != 0 || exact && folders != 1 {
			t.Errorf("exact=%v: folders calls = %d", exact, folders)
		}

		stub = &pipelineStub{exactPath: exact}
		p = adoPipeline(t, stub, map[string]string{"DefinitionId": "", "PipelineFolder": `\`})
		if _, err := p.List(context.Background(), PipelineRunFilter{}); err != nil {
			t.Fatalf("exact=%v root: %v", exact, err)
		}
		if last := stub.requests[len(stub.requests)-1]; !strings.Contains(last, "definitions=12%2C14%2C30%2C31%2C40&") {
			t.Errorf("exact=%v: root folder list request %s should name every definition", exact, last)
		}

		p = adoPipeline(t, &pipelineStub{exactPath: exact}, map[string]string{"DefinitionId": "", "PipelineFolder": `\Nope`})
		if _, err := p.List(context.Background(), PipelineRunFilter{}); err == nil || !strings.Contains(err.Error(), `\Nope`) {
			t.Errorf("exact=%v: empty folder: err = %v", exact, err)
		}
	}
}

func TestParseDefinitionIDs(t *testing.T) {
	ids, err := ParseDefinitionIDs("42, 7,42")
	if err != nil || len(ids) != 2 || ids[0] != 42 || ids[1] != 7 {
		t.Errorf("ids = %v, err = %v", ids, err)
	}
	for _, bad := range []string{"", " , ", "4x", "0", "-3", "1, 2.5"} {
		if _, err := ParseDefinitionIDs(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
	for in, want := range map[string]string{"Release/Services": `\Release\Services`, `\Release\`: `\Release`, "": `\`, `\`: `\`} {
		if got := NormalizePipelineFolder(in); got != want {
			t.Errorf("NormalizePipelineFolder(%q) = %q, want %q", in, got, want)
		}
	}
}

// pipelines lists a folder source's pipelines (kept for a while, so a second
// call asks Azure DevOps nothing); list's pipeline filter, by id or exact
// name in any case, sends only that pipeline's id to the builds call.
func TestAdoPipelinePipelinesAndFilter(t *testing.T) {
	stub := &pipelineStub{}
	p := adoPipeline(t, stub, map[string]string{"DefinitionId": "", "PipelineFolder": `\Release`})
	infos, cached, err := p.Pipelines(context.Background())
	if err != nil || cached {
		t.Fatalf("pipelines: %v, cached %v", err, cached)
	}
	if len(infos) != 2 || infos[0].ID != 12 || infos[0].Name != "P12" || infos[0].Folder != `\Release` ||
		infos[1].ID != 14 || infos[1].Folder != `\Release\Services\Api` || !strings.HasSuffix(infos[1].WebURL, "/_build?definitionId=14") {
		t.Fatalf("pipelines = %+v", infos)
	}
	before := stub.count("/proj/_apis/build/definitions")
	if _, cached, _ := p.Pipelines(context.Background()); !cached {
		t.Error("second pipelines call wasn't cached")
	}
	for _, sel := range []string{"p14", "14"} {
		stub.requests = nil
		if _, err := p.List(context.Background(), PipelineRunFilter{Pipeline: sel}); err != nil {
			t.Fatalf("pipeline %q: %v", sel, err)
		}
		if len(stub.requests) != 1 || !strings.Contains(stub.requests[0], "definitions=14&") {
			t.Errorf("pipeline %q: requests = %v, want one builds call for definition 14", sel, stub.requests)
		}
	}
	if stub.count("/proj/_apis/build/definitions") != 0 || before == 0 {
		t.Error("the folder was looked up again within the cache time")
	}
	_, err = p.List(context.Background(), PipelineRunFilter{Pipeline: "Nope"})
	if err == nil || !strings.Contains(err.Error(), "P12 (id 12, folder \\Release)") {
		t.Errorf("unknown pipeline: err = %v", err)
	}
}

// An IDs source's pipelines are read by id, in the configured order; an id
// Azure DevOps doesn't return is kept with a note.
func TestAdoPipelinePipelinesByID(t *testing.T) {
	stub := &pipelineStub{}
	p := adoPipeline(t, stub, map[string]string{"DefinitionId": "14, 99, 12"})
	infos, _, err := p.Pipelines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 3 || infos[0].ID != 14 || infos[0].Name != "P14" || infos[1].ID != 99 || infos[1].Note == "" || infos[2].ID != 12 {
		t.Fatalf("pipelines = %+v", infos)
	}
	if !strings.Contains(stub.requests[0], "definitionIds=14%2C99%2C12") || !strings.Contains(stub.requests[0], "queryOrder=definitionNameAscending") {
		t.Errorf("definitions request = %s", stub.requests[0])
	}
	// Listing all of an IDs source's runs needs no pipeline lookup.
	stub.requests = nil
	if _, err := p.List(context.Background(), PipelineRunFilter{}); err != nil || len(stub.requests) != 1 {
		t.Errorf("list: %v, requests %v", err, stub.requests)
	}
}

func TestMatchPipeline(t *testing.T) {
	all := []PipelineInfo{{ID: 1, Name: "Deploy", Folder: `\A`}, {ID: 2, Name: "deploy", Folder: `\B`}, {ID: 3, Name: "CI", File: "ci.yml"}}
	if m, err := matchPipeline(all, "CI.YML"); err != nil || m.ID != 3 {
		t.Errorf("file match: %+v, %v", m, err)
	}
	if m, err := matchPipeline(all, "2"); err != nil || m.ID != 2 {
		t.Errorf("id match: %+v, %v", m, err)
	}
	if _, err := matchPipeline(all, "Deploy"); err == nil || !strings.Contains(err.Error(), "id 1, folder \\A") || !strings.Contains(err.Error(), "id 2, folder \\B") {
		t.Errorf("shared name: err = %v", err)
	}
	if _, err := matchPipeline(all, "dep"); err == nil {
		t.Error("a partial name must not match")
	}
}

// get carries the run's context: the YAML file and variables of the
// pipeline at the run's revision (secrets masked), its template and
// queue-time parameters, and the work items linked to it.
func TestAdoPipelineGetContext(t *testing.T) {
	stub := &pipelineStub{}
	run, _, err := adoPipeline(t, stub, nil).Get(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if run.PipelineFile != "ci/azure-pipelines.yml" || run.Parameters["env"] != "prod" || run.Parameters["regions"] != `["eu","us"]` ||
		run.QueueVariables["system.debug"] != "true" || run.Variables["Config"] != "Release" || run.Variables["ApiKey"] != "***" {
		t.Errorf("context = file %q params %v queue %v vars %v", run.PipelineFile, run.Parameters, run.QueueVariables, run.Variables)
	}
	if len(run.WorkItems) != 1 || run.WorkItems[0].ID != "101" || !strings.HasSuffix(run.WorkItems[0].WebURL, "/proj/_workitems/edit/101") {
		t.Errorf("work items = %+v", run.WorkItems)
	}
	found := false
	for _, r := range stub.requests {
		found = found || strings.HasPrefix(r, "/proj/_apis/build/definitions/12?") && strings.Contains(r, "revision=7")
	}
	if !found {
		t.Errorf("definition not read at the run's revision: %v", stub.requests)
	}
}

// steps lists every stage, job and task whatever its result, with its log
// id — succeeded ones too — and every attempt of a rerun job; tests lists
// every result, passed ones too. Both are cached for a completed run.
func TestAdoPipelineStepsAndTests(t *testing.T) {
	stub := &pipelineStub{}
	p := adoPipeline(t, stub, nil)
	ctx := context.Background()
	steps, cached, err := p.Steps(ctx, 3)
	if err != nil || cached {
		t.Fatalf("steps: %v, cached %v", err, cached)
	}
	var got []string
	for _, s := range steps {
		got = append(got, fmt.Sprintf("%s|%s|%s|%d|%d", s.Type, s.Path, s.Result, s.LogID, s.Errors))
	}
	want := []string{"stage|Build|failed|0|0", "job|Build > Linux|failed|3|0", "task|Build > Linux > Checkout|succeeded|4|0",
		"task|Build > Linux > Compile|failed|5|1", "job|Build > Windows|failed|7|1", "task|Build > Windows > Test|succeeded|8|0"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("steps =\n%v\nwant\n%v", got, want)
	}
	if !strings.Contains(steps[2].WebURL, "&j=j1&t=t0") {
		t.Errorf("checkout web_url = %s", steps[2].WebURL)
	}
	if _, cached, _ := p.Steps(ctx, 3); !cached {
		t.Error("second steps read of a completed run wasn't cached")
	}

	rerun, _, err := p.Steps(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	attempts := map[string][]int{}
	for _, s := range rerun {
		attempts[s.Path] = append(attempts[s.Path], s.Attempt)
	}
	if fmt.Sprint(attempts["Build > Linux > Test"]) != "[2 1]" {
		t.Errorf("rerun task attempts = %v (steps %+v)", attempts, rerun)
	}

	tests, _, err := p.Tests(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != 2 || tests[0].Outcome != "Failed" || tests[1].Name != "Parser.Tests.Stable" || tests[1].Outcome != "Passed" ||
		tests[1].Flaky || tests[1].Attempt != 1 || tests[1].Duration != "20ms" {
		t.Errorf("tests = %+v", tests)
	}
}

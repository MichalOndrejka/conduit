// GitHub Actions workflow runs, read live (see pipelines.go), mirroring the
// Azure DevOps runs: a run's details list each failed job of every attempt
// (its log read on request by job id), the failed jobs' annotations — GitHub's
// counterpart of ADO's timeline issues —, the commits built since the
// previous run on the branch and the artifacts uploaded. GitHub has no test
// results API, so there are no tests.
package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// githubFailedConclusions are the job conclusions listed as failed steps.
var githubFailedConclusions = map[string]bool{"failure": true, "timed_out": true, "startup_failure": true}

type githubRun struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	DisplayTitle string     `json:"display_title"`
	RunNumber    int        `json:"run_number"`
	RunAttempt   int        `json:"run_attempt"`
	WorkflowID   int64      `json:"workflow_id"`
	Event        string     `json:"event"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion"`
	HeadBranch   string     `json:"head_branch"`
	HeadSHA      string     `json:"head_sha"`
	HTMLURL      string     `json:"html_url"`
	CreatedAt    string     `json:"created_at"`
	RunStartedAt string     `json:"run_started_at"`
	UpdatedAt    string     `json:"updated_at"`
	Path         string     `json:"path"` // the workflow file, e.g. .github/workflows/ci.yml
	Actor        githubUser `json:"actor"`
}

type githubJob struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	RunAttempt  int    `json:"run_attempt"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
	HTMLURL     string `json:"html_url"`
	Steps       []struct {
		Name        string `json:"name"`
		Number      int    `json:"number"`
		Status      string `json:"status"`
		Conclusion  string `json:"conclusion"`
		StartedAt   string `json:"started_at"`
		CompletedAt string `json:"completed_at"`
	} `json:"steps"`
}

type githubAnnotation struct {
	Path            string `json:"path"`
	StartLine       int    `json:"start_line"`
	AnnotationLevel string `json:"annotation_level"`
	Message         string `json:"message"`
}

// githubPipelineClient reads the runs of one repository's configured
// workflows.
type githubPipelineClient struct {
	g         *GitHubSource
	workflows []string
}

func (c *githubPipelineClient) cacheScope() string { return "github|" + c.g.repoAPI() }

func (c *githubPipelineClient) pipelinesKey() string {
	return "workflows|" + strings.ToLower(strings.Join(c.workflows, ","))
}

// resolvesPipelines: workflows are listed by their configured file or id.
func (c *githubPipelineClient) resolvesPipelines() bool { return false }

// covers: the run's workflow is a configured one, by id or file name. A
// server that doesn't say the run's workflow file is asked for the
// configured workflows' ids.
func (c *githubPipelineClient) covers(ctx context.Context, s *PipelineRunSummary) (bool, error) {
	if s.gh == nil {
		return false, nil
	}
	file, _, _ := strings.Cut(s.gh.Path, "@") // may end in @{ref}
	file = file[strings.LastIndex(file, "/")+1:]
	id := strconv.FormatInt(s.gh.WorkflowID, 10)
	for _, wf := range c.workflows {
		if wf == id || (file != "" && wf == file) {
			return true, nil
		}
	}
	if file != "" {
		return false, nil
	}
	infos, err := c.pipelines(ctx)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(infos, func(pi PipelineInfo) bool { return pi.ID == s.gh.WorkflowID }), nil
}

// pipelines reads each configured workflow, in the configured order.
func (c *githubPipelineClient) pipelines(ctx context.Context) ([]PipelineInfo, error) {
	if len(c.workflows) == 0 {
		return nil, fmt.Errorf("no workflow to list — use a pipeline-run source")
	}
	out := make([]PipelineInfo, 0, len(c.workflows))
	for _, wf := range c.workflows {
		var w struct {
			ID      int64  `json:"id"`
			Name    string `json:"name"`
			Path    string `json:"path"`
			HTMLURL string `json:"html_url"`
		}
		if _, err := c.g.getJSON(ctx, fmt.Sprintf("%s/actions/workflows/%s", c.g.repoAPI(), url.PathEscape(wf)), &w); err != nil {
			return nil, fmt.Errorf("reading workflow %q: %w", wf, err)
		}
		file := w.Path
		if i := strings.LastIndex(file, "/"); i >= 0 {
			file = file[i+1:]
		}
		out = append(out, PipelineInfo{ID: w.ID, Name: w.Name, File: file, WebURL: w.HTMLURL})
	}
	return out, nil
}

// list returns the newest runs across the source's workflows: each
// workflow's newest f.Top runs, merged newest first and cut to f.Top.
func (c *githubPipelineClient) list(ctx context.Context, f PipelineRunFilter) ([]PipelineRunSummary, error) {
	if len(c.workflows) == 0 {
		return nil, fmt.Errorf("no workflow to list — use a pipeline-run source")
	}
	workflows := c.workflows
	if f.only != nil {
		workflows = make([]string, len(f.only))
		for i, id := range f.only {
			workflows[i] = strconv.FormatInt(id, 10)
		}
	}
	var out []PipelineRunSummary
	for _, wf := range workflows {
		runs, err := c.listWorkflow(ctx, wf, f)
		if err != nil {
			return nil, err
		}
		out = append(out, runs...)
	}
	if len(workflows) > 1 {
		sort.SliceStable(out, func(i, j int) bool {
			ti, tj := parseTime(out[i].Queued), parseTime(out[j].Queued)
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			return out[i].ID > out[j].ID
		})
		if len(out) > f.Top {
			out = out[:f.Top]
		}
	}
	if out == nil {
		out = []PipelineRunSummary{}
	}
	return out, nil
}

func (c *githubPipelineClient) listWorkflow(ctx context.Context, workflow string, f PipelineRunFilter) ([]PipelineRunSummary, error) {
	q := url.Values{}
	q.Set("per_page", strconv.Itoa(f.Top))
	if f.Branch != "" {
		q.Set("branch", strings.TrimPrefix(f.Branch, "refs/heads/"))
	}
	if f.Reason != "" {
		q.Set("event", f.Reason)
	}
	if f.RequestedFor != "" {
		q.Set("actor", f.RequestedFor)
	}
	// GitHub's status parameter takes either a status or a conclusion.
	if f.Result != "" {
		q.Set("status", f.Result)
	} else if f.Status != "" {
		q.Set("status", f.Status)
	}
	var page struct {
		WorkflowRuns []githubRun `json:"workflow_runs"`
	}
	listURL := fmt.Sprintf("%s/actions/workflows/%s/runs?%s", c.g.repoAPI(), url.PathEscape(workflow), q.Encode())
	if _, err := c.g.getJSON(ctx, listURL, &page); err != nil {
		return nil, fmt.Errorf("listing runs of workflow %q: %w", workflow, err)
	}
	out := make([]PipelineRunSummary, 0, len(page.WorkflowRuns))
	for i := range page.WorkflowRuns {
		r := &page.WorkflowRuns[i]
		// Both given: the result went to GitHub, the status is checked here.
		if f.Result != "" && f.Status != "" && !strings.EqualFold(r.Status, f.Status) {
			continue
		}
		out = append(out, c.summaryOf(r))
	}
	return out, nil
}

func (c *githubPipelineClient) summary(ctx context.Context, id int64) (*PipelineRunSummary, error) {
	var r githubRun
	if _, err := c.g.getJSON(ctx, fmt.Sprintf("%s/actions/runs/%d", c.g.repoAPI(), id), &r); err != nil {
		return nil, fmt.Errorf("reading run %d: %w", id, err)
	}
	s := c.summaryOf(&r)
	return &s, nil
}

func (c *githubPipelineClient) summaryOf(r *githubRun) PipelineRunSummary {
	web := r.HTMLURL
	if !isWebURL(web) {
		web = fmt.Sprintf("%s/actions/runs/%d", c.g.repoWeb(), r.ID)
	}
	s := PipelineRunSummary{
		ID: r.ID, Number: strconv.Itoa(r.RunNumber), Pipeline: r.Name, Title: r.DisplayTitle,
		Status: r.Status, Result: r.Conclusion, Reason: r.Event,
		Branch: r.HeadBranch, Commit: r.HeadSHA, RequestedFor: r.Actor.Login,
		Queued: r.CreatedAt, Started: r.RunStartedAt, Attempt: max(r.RunAttempt, 1),
		WebURL: web, gh: r,
	}
	if strings.EqualFold(r.Status, "completed") {
		s.Finished = r.UpdatedAt
		if start, finish := parseTime(r.RunStartedAt), parseTime(r.UpdatedAt); !start.IsZero() && !finish.IsZero() {
			s.Duration = finish.Sub(start).Round(time.Second).String()
		}
	}
	return s
}

// log reads a job's complete log. GitHub deletes logs past the repository's
// retention; that is said instead of failing. GitHub addresses a job's log
// by the job alone, so the job is first checked to be of this run: another
// run's may be of a workflow the source doesn't cover.
func (c *githubPipelineClient) log(ctx context.Context, s *PipelineRunSummary, jobID int64) (string, error) {
	var job struct {
		RunID int64 `json:"run_id"`
	}
	if _, err := c.g.getJSON(ctx, fmt.Sprintf("%s/actions/jobs/%d", c.g.repoAPI(), jobID), &job); err != nil {
		return "", fmt.Errorf("reading job %d: %w", jobID, err)
	}
	if job.RunID != s.ID {
		return "", fmt.Errorf("job %d is not of run %d — take log_id from the run's steps", jobID, s.ID)
	}
	data, _, err := c.g.get(ctx, fmt.Sprintf("%s/actions/jobs/%d/logs", c.g.repoAPI(), jobID), "")
	var se *httpStatusError
	switch {
	case errors.As(err, &se) && (se.status == http.StatusGone || se.status == http.StatusNotFound):
		return fmt.Sprintf("(log of job %d no longer available on GitHub: HTTP %d)", jobID, se.status), nil
	case err != nil:
		return "", fmt.Errorf("reading log of job %d: %w", jobID, err)
	}
	return cleanLogText(string(data)), nil
}

// detail reads the jobs of every attempt, the annotations of each failed
// job, the run's changes and its artifacts.
// jobs lists the jobs of every attempt of a run.
func (c *githubPipelineClient) jobs(ctx context.Context, runID int64) ([]githubJob, error) {
	var jobs []githubJob
	err := c.g.pages(ctx, fmt.Sprintf("%s/actions/runs/%d/jobs?filter=all", c.g.repoAPI(), runID), func(data []byte) (int, bool, error) {
		var page struct {
			Jobs []githubJob `json:"jobs"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return 0, false, err
		}
		jobs = append(jobs, page.Jobs...)
		return len(page.Jobs), true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing jobs: %w", err)
	}
	return jobs, nil
}

// steps lists every job of every attempt and each job's steps. GitHub keeps
// one log per job, so a step's log_id is its job's.
func (c *githubPipelineClient) steps(ctx context.Context, s *PipelineRunSummary) ([]PipelineStepNode, error) {
	jobs, err := c.jobs(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	duration := func(start, finish string) string {
		if a, b := parseTime(start), parseTime(finish); !a.IsZero() && !b.IsZero() {
			return b.Sub(a).Round(time.Second).String()
		}
		return ""
	}
	out := []PipelineStepNode{}
	for _, j := range jobs {
		web := j.HTMLURL
		if !isWebURL(web) {
			web = fmt.Sprintf("%s/actions/runs/%d/job/%d", c.g.repoWeb(), s.ID, j.ID)
		}
		attempt := max(j.RunAttempt, 1)
		out = append(out, PipelineStepNode{Path: j.Name, Type: "job", Attempt: attempt, State: j.Status, Result: j.Conclusion,
			Started: j.StartedAt, Finished: j.CompletedAt, Duration: duration(j.StartedAt, j.CompletedAt), LogID: j.ID, WebURL: web})
		for _, st := range j.Steps {
			out = append(out, PipelineStepNode{Path: j.Name + " > " + st.Name, Type: "step", Attempt: attempt, State: st.Status,
				Result: st.Conclusion, Started: st.StartedAt, Finished: st.CompletedAt, Duration: duration(st.StartedAt, st.CompletedAt),
				LogID: j.ID, WebURL: fmt.Sprintf("%s#step:%d:1", web, st.Number)})
		}
	}
	return out, nil
}

// resultAttachments: GitHub has no test results, so none are attached.
func (c *githubPipelineClient) resultAttachments(context.Context, int, int) ([]PipelineFile, []string, error) {
	return nil, nil, nil
}

// tests: GitHub has no test results API.
func (c *githubPipelineClient) tests(context.Context, *PipelineRunSummary) ([]PipelineTest, error) {
	return nil, fmt.Errorf("GitHub Actions has no test results API — read the test step's log (steps mode, then log mode with search)")
}

func (c *githubPipelineClient) detail(ctx context.Context, s *PipelineRunSummary) (*PipelineRun, error) {
	r := s.gh
	run := &PipelineRun{
		PipelineRunSummary: *s, Repository: c.g.owner + "/" + c.g.repo, Attempts: max(r.RunAttempt, 1),
		Issues: []string{}, FailedSteps: []PipelineStep{}, Tests: []PipelineTest{},
	}

	run.PipelineFile = r.Path
	jobs, err := c.jobs(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	seenJob := map[string]bool{}
	for _, j := range jobs {
		if !githubFailedConclusions[j.Conclusion] {
			continue
		}
		label := j.Name
		if run.Attempts > 1 {
			label += fmt.Sprintf(" (attempt %d)", max(j.RunAttempt, 1))
		}
		annotations, err := c.annotations(ctx, j.ID)
		if err != nil {
			return nil, fmt.Errorf("annotations of job %q: %w", j.Name, err)
		}
		for _, a := range annotations {
			line := fmt.Sprintf("[%s] %s: %s", a.AnnotationLevel, label, strings.TrimSpace(a.Message))
			if a.Path != "" && a.Path != ".github" {
				line += fmt.Sprintf(" (%s:%d)", a.Path, a.StartLine)
			}
			run.Issues = append(run.Issues, line)
		}
		step := PipelineStep{Path: j.Name, Attempt: max(j.RunAttempt, 1), Result: j.Conclusion, LogID: j.ID, WebURL: j.HTMLURL}
		if !isWebURL(step.WebURL) {
			step.WebURL = fmt.Sprintf("%s/actions/runs/%d/job/%d", c.g.repoWeb(), r.ID, j.ID)
		}
		for _, st := range j.Steps {
			if githubFailedConclusions[st.Conclusion] {
				step.FailedTasks = append(step.FailedTasks, st.Name)
			}
		}
		run.FailedSteps = append(run.FailedSteps, step)
		if !seenJob[j.Name] {
			seenJob[j.Name] = true
			run.FailedJobs = append(run.FailedJobs, j.Name)
		}
	}

	changes, note, err := c.changes(ctx, r)
	if err != nil {
		return nil, err
	}
	run.Changes = changes
	if note != "" {
		run.Notes = append(run.Notes, note)
	}
	arts, err := c.artifacts(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	run.Artifacts = pipelineFiles(arts)
	return run, nil
}

func (c *githubPipelineClient) annotations(ctx context.Context, jobID int64) ([]githubAnnotation, error) {
	var all []githubAnnotation
	err := c.g.pages(ctx, fmt.Sprintf("%s/check-runs/%d/annotations", c.g.repoAPI(), jobID), func(data []byte) (int, bool, error) {
		var page []githubAnnotation
		if err := json.Unmarshal(data, &page); err != nil {
			return 0, false, err
		}
		all = append(all, page...)
		return len(page), true, nil
	})
	return all, err
}

// githubCompareCommit is one commit of a compare range.
type githubCompareCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name  string `json:"name"`
			Email string `json:"email"`
			Date  string `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}

// changes lists the commits r built since the previous run of its workflow
// on its branch, with a note when there is nothing to compare with.
func (c *githubPipelineClient) changes(ctx context.Context, r *githubRun) ([]PipelineChange, string, error) {
	out := []PipelineChange{}
	if r.WorkflowID == 0 || r.HeadBranch == "" || r.HeadSHA == "" {
		return out, "", nil
	}
	q := url.Values{}
	q.Set("branch", r.HeadBranch)
	q.Set("created", "<"+r.CreatedAt)
	q.Set("per_page", "1")
	var prev struct {
		WorkflowRuns []githubRun `json:"workflow_runs"`
	}
	if _, err := c.g.getJSON(ctx, fmt.Sprintf("%s/actions/workflows/%d/runs?%s", c.g.repoAPI(), r.WorkflowID, q.Encode()), &prev); err != nil {
		return nil, "", fmt.Errorf("finding the previous run on %s: %w", r.HeadBranch, err)
	}
	if len(prev.WorkflowRuns) == 0 {
		return out, "changes: no earlier run of this workflow on " + r.HeadBranch + " to compare with", nil
	}
	base := prev.WorkflowRuns[0].HeadSHA
	if base == "" || base == r.HeadSHA {
		return out, "", nil
	}
	total := 0
	var commits []githubCompareCommit
	err := c.g.pages(ctx, fmt.Sprintf("%s/compare/%s...%s", c.g.repoAPI(), base, r.HeadSHA), func(data []byte) (int, bool, error) {
		var page struct {
			TotalCommits int                   `json:"total_commits"`
			Commits      []githubCompareCommit `json:"commits"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return 0, false, err
		}
		total = page.TotalCommits
		commits = append(commits, page.Commits...)
		return len(page.Commits), len(commits) < total, nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("comparing %s...%s: %w", base, r.HeadSHA, err)
	}
	if len(commits) < total {
		return nil, "", fmt.Errorf("compare %s...%s listed %d of %d commits", base, r.HeadSHA, len(commits), total)
	}
	for _, cm := range commits {
		msg, _, _ := strings.Cut(strings.TrimSpace(cm.Commit.Message), "\n")
		out = append(out, PipelineChange{
			ID: cm.SHA, Author: strings.TrimSpace(cm.Commit.Author.Name + " " + angle(cm.Commit.Author.Email)),
			Date: cm.Commit.Author.Date, Message: msg,
		})
	}
	return out, "", nil
}

// artifacts lists the artifacts a workflow run uploaded — names, sizes,
// expiry and download links, never their contents.
func (c *githubPipelineClient) artifacts(ctx context.Context, runID int64) ([]attachmentInfo, error) {
	var out []attachmentInfo
	err := c.g.pages(ctx, fmt.Sprintf("%s/actions/runs/%d/artifacts", c.g.repoAPI(), runID), func(data []byte) (int, bool, error) {
		var page struct {
			Artifacts []struct {
				ID          int64  `json:"id"`
				Name        string `json:"name"`
				SizeInBytes int64  `json:"size_in_bytes"`
				Expired     bool   `json:"expired"`
				CreatedAt   string `json:"created_at"`
				ExpiresAt   string `json:"expires_at"`
			} `json:"artifacts"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return 0, false, err
		}
		for _, a := range page.Artifacts {
			info := attachmentInfo{Name: a.Name, Kind: "zip", Size: a.SizeInBytes, Created: a.CreatedAt}
			switch {
			case a.Expired:
				info.Note = "expired, no longer downloadable"
			case a.ExpiresAt != "":
				info.Note = "expires " + a.ExpiresAt
			}
			if !a.Expired {
				// The browser download link; the API's archive_download_url needs a token.
				info.URL = fmt.Sprintf("%s/actions/runs/%d/artifacts/%d", c.g.repoWeb(), runID, a.ID)
			}
			out = append(out, info)
		}
		return len(page.Artifacts), true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing artifacts: %w", err)
	}
	return out, nil
}

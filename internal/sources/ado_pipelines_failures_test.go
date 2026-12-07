package sources

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Each Azure DevOps endpoint is made to fail in turn: the reads that a tool's
// answer depends on return an error, while enrichments (artifacts, linked
// work items, the pipeline definition) degrade without failing the call.
func TestAdoPipelineEndpointFailures(t *testing.T) {
	const (
		get3 = iota
		get2
		steps2
		tests3
		list
		pipelines
		log
		reads
	)
	cases := []struct {
		fail string
		want [reads]bool // which reads fail
	}{
		{"/timeline", [reads]bool{get3: true, get2: true, steps2: true, tests3: true}},
		{"/timeline/tl-2a1", [reads]bool{get2: true, steps2: true}},
		{"/changes", [reads]bool{get3: true, get2: true}},
		{"/artifacts", [reads]bool{}},
		{"/workitems", [reads]bool{}},
		{"build/definitions/12", [reads]bool{}},
		{"test/runs", [reads]bool{get3: true, get2: true, tests3: true}},
		{"test/Runs/100/results", [reads]bool{get3: true, tests3: true}},
		{"test/Runs/100/attachments", [reads]bool{}},
		{"/logs/", [reads]bool{log: true}},
		{"build/builds/3", [reads]bool{get3: true, tests3: true, log: true}},
		{"build/definitions", [reads]bool{pipelines: true}},
		{"build/builds?", [reads]bool{list: true}},
	}
	for _, c := range cases {
		t.Run(c.fail, func(t *testing.T) {
			stub := &pipelineStub{}
			inner := stub.handler(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.String(), c.fail) {
					http.NotFound(w, r)
					return
				}
				inner(w, r)
			}))
			t.Cleanup(srv.Close)
			p, err := PipelineProviderFor(pipelineSrc(srv.URL, nil), fakeSecrets{})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			var got [reads]error
			_, _, got[get3] = p.Get(ctx, 3)
			_, _, got[get2] = p.Get(ctx, 2)
			_, _, got[steps2] = p.Steps(ctx, 2)
			_, _, got[tests3] = p.Tests(ctx, 3)
			_, got[list] = p.List(ctx, PipelineRunFilter{})
			_, _, got[pipelines] = p.Pipelines(ctx)
			_, _, got[log] = p.Log(ctx, 3, 5)
			names := [reads]string{"Get(3)", "Get(2)", "Steps(2)", "Tests(3)", "List", "Pipelines", "Log"}
			for i := range got {
				if (got[i] != nil) != c.want[i] {
					t.Errorf("failing %q: %s error = %v, want an error: %v", c.fail, names[i], got[i], c.want[i])
				}
			}
		})
	}
}

func TestAdoPipelineFolderListingFailures(t *testing.T) {
	for _, fail := range []string{"build/folders", "build/definitions"} {
		stub := &pipelineStub{exactPath: true}
		inner := stub.handler(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.String(), fail) {
				http.NotFound(w, r)
				return
			}
			inner(w, r)
		}))
		p, err := PipelineProviderFor(pipelineSrc(srv.URL, map[string]string{"DefinitionId": "", "PipelineFolder": `\Release`}), fakeSecrets{})
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		if _, err := p.List(context.Background(), PipelineRunFilter{}); err == nil {
			t.Errorf("failing %s: List should fail", fail)
		}
		srv.Close()
	}
}

package sources

import (
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func TestCollectionForRoutesEachSourceType(t *testing.T) {
	cases := map[string]string{
		models.SourceBacklog:       models.CollectionBacklog,
		models.SourceRequirements:  models.CollectionRequirements,
		models.SourceGitCommits:    models.CollectionCommits,
		models.SourceCodeRepo:      models.CollectionSourceCode,
		models.SourceTestCodeRepo:  models.CollectionTestCode,
		models.SourceDocumentation: models.CollectionDocumentation,
		"something-unknown":        models.CollectionDocumentation,
		models.SourcePipelineRun:   "",
		models.SourcePullRequest:   "",
	}
	for typ, want := range cases {
		if got := CollectionFor(&models.SourceDefinition{Type: typ}); got != want {
			t.Errorf("CollectionFor(%q) = %q, want %q", typ, got, want)
		}
	}
}

func TestErrLiveSourceNamesTheType(t *testing.T) {
	err := errLiveSource(&models.SourceDefinition{Type: models.SourcePullRequest})
	if err == nil || !strings.Contains(err.Error(), models.SourcePullRequest) || !strings.Contains(err.Error(), "never synced") {
		t.Errorf("err = %v", err)
	}
}

package models

import "testing"

func TestGetConfigReturnsEmptyStringForNilConfig(t *testing.T) {
	s := &SourceDefinition{}
	if got := s.GetConfig("anything"); got != "" {
		t.Errorf("GetConfig on nil Config = %q, want empty string", got)
	}
}

func TestGetConfigReturnsValueOrEmptyString(t *testing.T) {
	s := &SourceDefinition{Config: map[string]string{"branch": "main"}}
	if got := s.GetConfig("branch"); got != "main" {
		t.Errorf("GetConfig(%q) = %q, want %q", "branch", got, "main")
	}
	if got := s.GetConfig("missing"); got != "" {
		t.Errorf("GetConfig(%q) = %q, want empty string", "missing", got)
	}
}

func TestTagKeyPrefixesWithTag(t *testing.T) {
	if got := TagKey("source_id"); got != "tag_source_id" {
		t.Errorf("TagKey(%q) = %q, want %q", "source_id", got, "tag_source_id")
	}
	if got := TagKey(""); got != TagPrefix {
		t.Errorf("TagKey(%q) = %q, want %q", "", got, TagPrefix)
	}
}

func TestPropKeyPrefixesWithProp(t *testing.T) {
	if got := PropKey("guidance"); got != "prop_guidance" {
		t.Errorf("PropKey(%q) = %q, want %q", "guidance", got, "prop_guidance")
	}
	if got := PropKey(""); got != PropPrefix {
		t.Errorf("PropKey(%q) = %q, want %q", "", got, PropPrefix)
	}
}

func TestIsLiveTypeOnlyForPipelineRunsAndPullRequests(t *testing.T) {
	for typ, want := range map[string]bool{
		SourcePipelineRun: true, SourcePullRequest: true,
		SourceBacklog: false, SourceCodeRepo: false, SourceGitCommits: false, "": false,
	} {
		if got := IsLiveType(typ); got != want {
			t.Errorf("IsLiveType(%q) = %v, want %v", typ, got, want)
		}
	}
}

func TestStatsProviderDefaultsToAzureDevOps(t *testing.T) {
	for _, tc := range []struct {
		cfg  map[string]string
		want string
	}{
		{nil, "azure-devops"},
		{map[string]string{"Provider": "api"}, "azure-devops"},
		{map[string]string{"Provider": "github"}, "github"},
	} {
		s := &SourceDefinition{Config: tc.cfg}
		if got := s.StatsProvider(); got != tc.want {
			t.Errorf("StatsProvider() with %v = %q, want %q", tc.cfg, got, tc.want)
		}
	}
}

func TestSortKeyPrefixesWithSortPrefix(t *testing.T) {
	if got := SortKey("date"); got != "s_date" {
		t.Errorf("SortKey = %q", got)
	}
}

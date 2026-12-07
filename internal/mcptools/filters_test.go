package mcptools

import (
	"strings"
	"testing"

	"github.com/MichalOndrejka/conduit/internal/models"
)

func TestParseFiltersBuildsConditions(t *testing.T) {
	fields := collectionFilters[models.CollectionCommits]
	conds, err := parseFilters(map[string]any{
		"repository": "App",
		"author":     []any{"Ann", "Bob"},
		"since":      "2026-01-01",
		"until":      "2026-01-31",
	}, fields)
	if err != nil {
		t.Fatal(err)
	}
	if len(conds) != 3 {
		t.Fatalf("conds = %+v", conds)
	}
	if conds[0].Key != models.FilterKey("author") || len(conds[0].Match.Any) != 2 {
		t.Errorf("author condition = %+v", conds[0])
	}
	if conds[1].Key != models.FilterKey("repository") || conds[1].Match.Value == "" {
		t.Errorf("repository condition = %+v", conds[1])
	}
	r := conds[2].Range
	if conds[2].Key != models.FilterDateKey || r == nil || r.Gte == nil || r.Lte == nil {
		t.Fatalf("date condition = %+v", conds[2])
	}
	// until covers the whole day.
	if *r.Lte-*r.Gte != 30*86400+86399 {
		t.Errorf("range = %v..%v", *r.Gte, *r.Lte)
	}
}

func TestParseFiltersNilAndBlankValues(t *testing.T) {
	if conds, err := parseFilters(nil, nil); err != nil || conds != nil {
		t.Fatalf("nil filters: %v, %v", conds, err)
	}
	conds, err := parseFilters(map[string]any{"repository": "  "}, collectionFilters[models.CollectionCommits])
	if err != nil || len(conds) != 0 {
		t.Fatalf("blank value: %v, %v", conds, err)
	}
}

func TestParseFiltersRejectsBadInput(t *testing.T) {
	fields := collectionFilters[models.CollectionCommits]
	for name, c := range map[string]struct {
		raw  any
		want string
	}{
		"not an object":    {"x", "must be an object"},
		"unknown filter":   {map[string]any{"nope": "x"}, "unknown filter"},
		"date not string":  {map[string]any{"since": 5.0}, "must be a date string"},
		"bad date":         {map[string]any{"since": "yesterday"}, "YYYY-MM-DD"},
		"number value":     {map[string]any{"repository": 5.0}, "string or an array"},
		"non-string array": {map[string]any{"repository": []any{"a", 1.0}}, "must be strings"},
	} {
		_, err := parseFilters(c.raw, fields)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

func TestParseFiltersAcceptsRFC3339(t *testing.T) {
	conds, err := parseFilters(map[string]any{"since": "2026-01-01T00:00:00Z"}, collectionFilters[models.CollectionCommits])
	if err != nil || len(conds) != 1 || *conds[0].Range.Gte != 1767225600 {
		t.Fatalf("conds = %+v, err = %v", conds, err)
	}
}

func TestParseFiltersForExpandsMe(t *testing.T) {
	fields := collectionFilters[models.CollectionCommits]
	conds, err := parseFiltersFor(map[string]any{"author": []any{"ME", "Zed"}}, fields, []string{"ann@x.io"})
	if err != nil || len(conds) != 1 || len(conds[0].Match.Any) != 2 {
		t.Fatalf("conds = %+v, err = %v", conds, err)
	}
	_, err = parseFiltersFor(map[string]any{"author": "me"}, fields, nil)
	if err == nil || !strings.Contains(err.Error(), `"me" is unknown`) {
		t.Errorf("err = %v", err)
	}
}

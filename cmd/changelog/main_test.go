package main

import (
	"os"
	"strings"
	"testing"
)

const valid = `# Changelog

<!--
template comment
### Added
-->

## [Unreleased]

### Added

- New thing
  spanning two lines

## [0.2.0] - 2026-11-20

### Upgrade notes

- Re-sync every source.

### Fixed

- A bug.

## [0.1.0] - 2026-11-01

### Added

- First release.
`

func TestParseValid(t *testing.T) {
	cl, err := Parse(valid)
	if err != nil {
		t.Fatal(err)
	}
	if got := cl.String(); got != valid {
		t.Errorf("String() is not canonical round trip:\n%s", got)
	}
}

func TestRepoChangelogIsValid(t *testing.T) {
	data, err := os.ReadFile("../../" + fileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(string(data)); err != nil {
		t.Fatal(err)
	}
}

func TestParseRejects(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"no unreleased":   {"# Changelog\n\n## [0.1.0] - 2026-11-01\n\n### Added\n\n- x\n", "first version must be"},
		"unknown section": {"# Changelog\n\n## [Unreleased]\n\n### Improvements\n\n- x\n", "unknown section"},
		"out of order":    {"# Changelog\n\n## [Unreleased]\n\n### Fixed\n\n- x\n\n### Added\n\n- y\n", "out of order"},
		"empty section":   {"# Changelog\n\n## [Unreleased]\n\n### Added\n", "is empty"},
		"loose text":      {"# Changelog\n\n## [Unreleased]\n\nSome prose\n", "outside a section"},
		"not a bullet":    {"# Changelog\n\n## [Unreleased]\n\n### Added\n\n* x\n", `start with "- "`},
		"bad heading":     {"# Changelog\n\n## [Unreleased]\n\n## 0.1.0\n", "version heading"},
		"order":           {"# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-11-01\n\n### Added\n\n- x\n\n## [0.2.0] - 2026-11-02\n\n### Added\n\n- y\n", "newest first"},
		"empty release":   {"# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-11-01\n", "no entries"},
		"duplicate":       {"# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-11-01\n\n### Added\n\n- x\n\n## [0.1.0] - 2026-11-01\n\n### Added\n\n- x\n", "twice"},
		"no title":        {"## [Unreleased]\n", `start with "# Changelog"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(c.text)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want containing %q", err, c.want)
			}
		})
	}
}

func TestReleaseAndNotes(t *testing.T) {
	cl, err := Parse(valid)
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Release("0.2.0", "2026-12-01"); err == nil {
		t.Error("releasing an existing version should fail")
	}
	if err := cl.Release("0.1.5", "2026-12-01"); err == nil {
		t.Error("releasing an older version should fail")
	}
	if err := cl.Release("0.3.0", "2026-12-01"); err != nil {
		t.Fatal(err)
	}
	out := cl.String()
	if !strings.Contains(out, "## [Unreleased]\n\n## [0.3.0] - 2026-12-01\n\n### Added\n\n- New thing") {
		t.Errorf("unexpected release layout:\n%s", out)
	}
	if _, err := Parse(out); err != nil {
		t.Fatalf("released changelog no longer parses: %v", err)
	}
	if err := cl.Release("0.4.0", "2026-12-02"); err == nil {
		t.Error("releasing an empty [Unreleased] should fail")
	}
	notes, err := cl.Notes("0.2.0")
	if err != nil {
		t.Fatal(err)
	}
	if notes != "### Upgrade notes\n\n- Re-sync every source.\n\n### Fixed\n\n- A bug.\n" {
		t.Errorf("notes = %q", notes)
	}
	if _, err := cl.Notes("9.9.9"); err == nil {
		t.Error("notes for a missing version should fail")
	}
}

// inTempDir runs the test in a temp directory holding a CHANGELOG.md with
// content (none when content is empty), since run works on ./CHANGELOG.md.
func inTempDir(t *testing.T, content string) {
	t.Helper()
	t.Chdir(t.TempDir())
	if content != "" {
		if err := os.WriteFile(fileName, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunRejectsBadInvocations(t *testing.T) {
	tests := []struct {
		name    string
		content string
		args    []string
		want    string
	}{
		{"no arguments", valid, nil, "usage"},
		{"missing file", "", []string{"check"}, "CHANGELOG.md"},
		{"malformed file", "nonsense\n", []string{"check"}, "not in the expected structure"},
		{"unknown command", valid, []string{"frobnicate"}, `unknown command "frobnicate"`},
		{"notes without version", valid, []string{"notes"}, "usage: changelog notes"},
		{"release without version", valid, []string{"release"}, "usage: changelog release"},
		{"notes for unreleased version", valid, []string{"notes", "9.9.9"}, "has no [9.9.9] entry"},
		{"release with bad version", valid, []string{"release", "banana"}, "not a version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inTempDir(t, tc.content)
			err := run(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run(%v) error = %v, want containing %q", tc.args, err, tc.want)
			}
		})
	}
}

func TestRunCheckAcceptsValidFileWithoutRewriting(t *testing.T) {
	inTempDir(t, valid)
	if err := run([]string{"check"}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(fileName)
	if string(got) != valid {
		t.Error("check modified the file")
	}
}

func TestRunNotesAcceptsVPrefixedVersion(t *testing.T) {
	inTempDir(t, valid)
	if err := run([]string{"notes", "v0.2.0"}); err != nil {
		t.Fatal(err)
	}
}

func TestRunReleaseRewritesFileWithDatedVersion(t *testing.T) {
	inTempDir(t, valid)
	if err := run([]string{"release", "v0.3.0"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(fileName)
	if err != nil {
		t.Fatal(err)
	}
	cl, err := Parse(string(data))
	if err != nil {
		t.Fatalf("rewritten file is invalid: %v", err)
	}
	if len(cl.Versions) != 4 || cl.Versions[0].Name != "Unreleased" || len(cl.Versions[0].Sections) != 0 {
		t.Fatalf("versions = %+v", cl.Versions)
	}
	if v := cl.Versions[1]; v.Name != "0.3.0" || v.Date == "" || len(v.Sections) != 1 {
		t.Errorf("released = %+v", v)
	}
}

func TestRunReleaseFailsWhenNothingToRelease(t *testing.T) {
	empty := strings.Replace(valid, "### Added\n\n- New thing\n  spanning two lines\n\n", "", 1)
	inTempDir(t, empty)
	err := run([]string{"release", "0.3.0"})
	if err == nil || !strings.Contains(err.Error(), "no entries") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseReportsStructuralProblems(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		{"missing title", "text\n\n## [Unreleased]\n", `must start with "# Changelog"`},
		{"unreleased not first", "# Changelog\n\n## [0.1.0] - 2026-01-01\n\n### Added\n\n- x\n", `first version must be "## [Unreleased]"`},
		{"comment after versions", "# Changelog\n\n## [Unreleased]\n\n<!-- c -->\n", "comments belong only at the top"},
		{"section before version", "# Changelog\n\n### Added\n", "before any version"},
		{"stray heading", "# Changelog\n\n## [Unreleased]\n\n#### deep\n", "unexpected heading"},
		{"text outside section", "# Changelog\n\n## [Unreleased]\n\nloose\n", "text outside a section"},
		{"entry without dash", "# Changelog\n\n## [Unreleased]\n\n### Added\n\nloose\n", `entries start with "- "`},
		{"bad date", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-13-45\n\n### Added\n\n- x\n", "invalid date"},
		{"bad heading", "# Changelog\n\n## [Unreleased]\n\n## nonsense\n", "version heading must be"},
		{"duplicate version", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-01-01\n\n### Added\n\n- x\n\n## [0.1.0] - 2026-01-01\n\n### Added\n\n- x\n", "appears twice"},
		{"order", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-01-01\n\n### Added\n\n- x\n\n## [0.2.0] - 2026-01-02\n\n### Added\n\n- x\n", "newest first"},
		{"unreleased twice", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-01-01\n\n### Added\n\n- x\n\n## [Unreleased]\n", "appears twice"},
		{"empty release", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0] - 2026-01-01\n", "has no entries"},
		{"unknown section", "# Changelog\n\n## [Unreleased]\n\n### Whatever\n\n- x\n", "unknown section"},
		{"section order", "# Changelog\n\n## [Unreleased]\n\n### Fixed\n\n- x\n\n### Added\n\n- y\n", "out of order"},
		{"empty section", "# Changelog\n\n## [Unreleased]\n\n### Added\n", "is empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestParseAcceptsCRLF(t *testing.T) {
	cl, err := Parse(strings.ReplaceAll(valid, "\n", "\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cl.String() != valid {
		t.Error("CRLF input did not normalise to the canonical layout")
	}
}

func TestFirstNonBlankSkipsBlankLines(t *testing.T) {
	if got := firstNonBlank([]string{"", "  ", "x", "y"}); got != "x" {
		t.Errorf("got %q", got)
	}
	if got := firstNonBlank([]string{"", " "}); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestNotesRejectsNonVersion(t *testing.T) {
	cl, err := Parse(valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Notes("latest"); err == nil {
		t.Error("expected an error for a non-version")
	}
}

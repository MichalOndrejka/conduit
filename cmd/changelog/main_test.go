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

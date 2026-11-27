// Command changelog keeps CHANGELOG.md in one fixed structure, so every
// release's notes read the same way:
//
//	go run ./cmd/changelog check            validate CHANGELOG.md (CI runs this)
//	go run ./cmd/changelog release 1.2.0    turn [Unreleased] into [1.2.0] - today
//	go run ./cmd/changelog notes 1.2.0      print 1.2.0's entries (the GitHub Release body)
//
// The structure: a "# Changelog" title, then "## [Unreleased]", then
// "## [X.Y.Z] - YYYY-MM-DD" releases, newest first. Inside a version only
// the headings in Sections may appear, in that order, each with at least one
// "- " entry (continuation lines are indented). Empty headings are not
// allowed anywhere, so an entry is only ever added under the heading it
// belongs to.
package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Sections are the only headings a version may have, in this order.
var Sections = []string{
	"Upgrade notes", // what a user must do or expect when upgrading: re-sync, re-embed, renamed tools, settings to check
	"Added",
	"Changed",
	"Deprecated",
	"Removed",
	"Fixed",
	"Security",
}

const fileName = "CHANGELOG.md"

var (
	unreleasedRe = regexp.MustCompile(`^## \[Unreleased\]$`)
	releaseRe    = regexp.MustCompile(`^## \[(\d+\.\d+\.\d+)\] - (\d{4}-\d{2}-\d{2})$`)
	semverRe     = regexp.MustCompile(`^\d+\.\d+\.\d+$`)
)

// Version is one "## " block of the changelog.
type Version struct {
	Name     string // "Unreleased" or "X.Y.Z"
	Date     string // "" for Unreleased
	Line     int    // 1-based line of its heading
	Sections []Section
}

// Section is one "### " block of a version.
type Section struct {
	Title   string
	Entries []string // each entry with its continuation lines, "- " included
}

// Changelog is a parsed CHANGELOG.md: the text before the first version,
// then the versions in file order.
type Changelog struct {
	Preamble []string
	Versions []Version
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "changelog:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: changelog check | release X.Y.Z | notes X.Y.Z")
	}
	data, err := os.ReadFile(fileName)
	if err != nil {
		return err
	}
	cl, err := Parse(string(data))
	if err != nil {
		return err
	}
	switch args[0] {
	case "check":
		return nil
	case "notes":
		if len(args) != 2 {
			return errors.New("usage: changelog notes X.Y.Z")
		}
		notes, err := cl.Notes(strings.TrimPrefix(args[1], "v"))
		if err != nil {
			return err
		}
		fmt.Print(notes)
		return nil
	case "release":
		if len(args) != 2 {
			return errors.New("usage: changelog release X.Y.Z")
		}
		if err := cl.Release(strings.TrimPrefix(args[1], "v"), time.Now().Format("2006-01-02")); err != nil {
			return err
		}
		return os.WriteFile(fileName, []byte(cl.String()), 0o644)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

// Parse reads and validates a changelog.
func Parse(text string) (*Changelog, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	cl := &Changelog{}
	var problems []string
	bad := func(line int, format string, a ...any) {
		problems = append(problems, fmt.Sprintf("line %d: %s", line, fmt.Sprintf(format, a...)))
	}
	var cur *Version
	var sec *Section
	inComment := false
	for i, line := range lines {
		n := i + 1
		trimmed := strings.TrimSpace(line)
		// HTML comments (the template at the top) are kept verbatim and
		// never parsed as structure.
		if inComment || strings.HasPrefix(trimmed, "<!--") {
			inComment = !strings.Contains(trimmed, "-->")
			if cur == nil {
				cl.Preamble = append(cl.Preamble, line)
			} else {
				bad(n, "comments belong only at the top of the file")
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "## "):
			v := Version{Line: n}
			if unreleasedRe.MatchString(line) {
				v.Name = "Unreleased"
			} else if m := releaseRe.FindStringSubmatch(line); m != nil {
				v.Name, v.Date = m[1], m[2]
				if _, err := time.Parse("2006-01-02", v.Date); err != nil {
					bad(n, "invalid date %q", v.Date)
				}
			} else {
				bad(n, `version heading must be "## [Unreleased]" or "## [X.Y.Z] - YYYY-MM-DD", got %q`, line)
			}
			cl.Versions = append(cl.Versions, v)
			cur, sec = &cl.Versions[len(cl.Versions)-1], nil
		case strings.HasPrefix(line, "### "):
			if cur == nil {
				bad(n, "section %q before any version", line)
				continue
			}
			title := strings.TrimPrefix(line, "### ")
			cur.Sections = append(cur.Sections, Section{Title: title})
			sec = &cur.Sections[len(cur.Sections)-1]
		case strings.HasPrefix(line, "#"):
			if cur != nil || line != "# Changelog" {
				bad(n, "unexpected heading %q (only \"# Changelog\", \"## \" versions and \"### \" sections)", line)
			}
			if cur == nil {
				cl.Preamble = append(cl.Preamble, line)
			}
		case cur == nil:
			cl.Preamble = append(cl.Preamble, line)
		case trimmed == "":
			// blank lines between blocks are normalised away by String()
		case sec == nil:
			bad(n, "text outside a section; put it under one of: %s", strings.Join(Sections, ", "))
		case strings.HasPrefix(line, "- "):
			sec.Entries = append(sec.Entries, line)
		case strings.HasPrefix(line, "  ") && len(sec.Entries) > 0:
			sec.Entries[len(sec.Entries)-1] += "\n" + line
		default:
			bad(n, `entries start with "- " (continuation lines are indented two spaces)`)
		}
	}
	if len(cl.Preamble) == 0 || strings.TrimSpace(firstNonBlank(cl.Preamble)) != "# Changelog" {
		problems = append(problems, `the file must start with "# Changelog"`)
	}
	problems = append(problems, cl.validate()...)
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s is not in the expected structure:\n  %s", fileName, strings.Join(problems, "\n  "))
	}
	return cl, nil
}

func firstNonBlank(lines []string) string {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

func (cl *Changelog) validate() []string {
	var problems []string
	bad := func(line int, format string, a ...any) {
		problems = append(problems, fmt.Sprintf("line %d: %s", line, fmt.Sprintf(format, a...)))
	}
	if len(cl.Versions) == 0 || cl.Versions[0].Name != "Unreleased" {
		problems = append(problems, `the first version must be "## [Unreleased]"`)
	}
	seen := map[string]bool{}
	var prev []int
	for _, v := range cl.Versions {
		if v.Name == "" {
			continue // already reported
		}
		if seen[v.Name] {
			bad(v.Line, "version %s appears twice", v.Name)
		}
		seen[v.Name] = true
		if v.Name == "Unreleased" {
			if v.Line != cl.Versions[0].Line {
				bad(v.Line, "[Unreleased] must be the first version")
			}
		} else {
			cur := semver(v.Name)
			if prev != nil && !less(cur, prev) {
				bad(v.Line, "%s is listed below a lower or equal version; newest first", v.Name)
			}
			prev = cur
			if len(v.Sections) == 0 {
				bad(v.Line, "release %s has no entries", v.Name)
			}
		}
		last := -1
		for _, s := range v.Sections {
			idx := indexOf(Sections, s.Title)
			switch {
			case idx < 0:
				bad(v.Line, "%s: unknown section %q; allowed, in order: %s", v.Name, s.Title, strings.Join(Sections, ", "))
			case idx <= last:
				bad(v.Line, "%s: section %q is out of order or repeated; order: %s", v.Name, s.Title, strings.Join(Sections, ", "))
			}
			if idx > last {
				last = idx
			}
			if len(s.Entries) == 0 {
				bad(v.Line, "%s: section %q is empty; remove the heading", v.Name, s.Title)
			}
		}
	}
	return problems
}

// Notes returns a released version's sections as Markdown.
func (cl *Changelog) Notes(version string) (string, error) {
	if !semverRe.MatchString(version) {
		return "", fmt.Errorf("%q is not a version X.Y.Z", version)
	}
	for _, v := range cl.Versions {
		if v.Name == version {
			return sectionsText(v.Sections), nil
		}
	}
	return "", fmt.Errorf("%s has no [%s] entry; run `go run ./cmd/changelog release %s` and commit it before tagging", fileName, version, version)
}

// Release turns [Unreleased] into [version] - date and starts a new, empty
// [Unreleased] above it.
func (cl *Changelog) Release(version, date string) error {
	if !semverRe.MatchString(version) {
		return fmt.Errorf("%q is not a version X.Y.Z", version)
	}
	un := &cl.Versions[0]
	if len(un.Sections) == 0 {
		return errors.New("[Unreleased] has no entries to release")
	}
	for _, v := range cl.Versions[1:] {
		if v.Name == version {
			return fmt.Errorf("%s is already released", version)
		}
		if !less(semver(v.Name), semver(version)) {
			return fmt.Errorf("%s is not newer than the latest release %s", version, v.Name)
		}
		break
	}
	released := Version{Name: version, Date: date, Sections: un.Sections}
	cl.Versions = append([]Version{{Name: "Unreleased"}, released}, cl.Versions[1:]...)
	return nil
}

// String renders the changelog in its canonical layout.
func (cl *Changelog) String() string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(strings.Join(cl.Preamble, "\n"), "\n"))
	for _, v := range cl.Versions {
		b.WriteString("\n\n")
		if v.Name == "Unreleased" {
			b.WriteString("## [Unreleased]")
		} else {
			fmt.Fprintf(&b, "## [%s] - %s", v.Name, v.Date)
		}
		if len(v.Sections) > 0 {
			b.WriteString("\n\n")
			b.WriteString(strings.TrimRight(sectionsText(v.Sections), "\n"))
		}
	}
	b.WriteString("\n")
	return b.String()
}

func sectionsText(secs []Section) string {
	var parts []string
	for _, s := range secs {
		parts = append(parts, "### "+s.Title+"\n\n"+strings.Join(s.Entries, "\n"))
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func semver(v string) []int {
	var a, b, c int
	fmt.Sscanf(v, "%d.%d.%d", &a, &b, &c)
	return []int{a, b, c}
}

func less(a, b []int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

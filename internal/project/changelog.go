package project

import (
	"regexp"
	"slices"
	"strings"
)

// Every change adds a line to the same few lines of the changelog. Git sees a
// conflict in that, or worse: it files a late line under a version that is
// already out. These functions treat the lines as the list they are.

// ChangelogNames are the files that may hold the changelog, best guess first.
var ChangelogNames = []string{"CHANGELOG.md", "Changelog.md", "changelog.md", "docs/CHANGELOG.md", "CHANGES.md", "HISTORY.md"}

// Entry is one changelog item and the heading it goes under, such as "Added".
type Entry struct{ Group, Text string }

// changelog is a file cut around its [Unreleased] section.
type changelog struct {
	before  []string
	heading string // empty when there is no such section
	body    []string
	after   []string
}

var linkRe = regexp.MustCompile(`^\[[^\]]+\]: `)

func cutChangelog(src string) changelog {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	next := func(from int) int { // the next version, or the links at the end
		for i := from; i < len(lines); i++ {
			if strings.HasPrefix(lines[i], "## ") || linkRe.MatchString(lines[i]) {
				return i
			}
		}
		return len(lines)
	}
	for i, l := range lines {
		if m := releaseRe.FindStringSubmatch(l); m != nil && strings.EqualFold(m[1], "unreleased") {
			end := next(i + 1)
			return changelog{lines[:i], l, lines[i+1 : end], lines[end:]}
		}
	}
	i := next(0)
	return changelog{before: lines[:i], after: lines[i:]}
}

// section is one "### " part of [Unreleased]. The first has no name and holds
// what comes before any heading.
type section struct {
	name    string
	at, end int // its heading, and the line after its last text
	entries []string
	other   string // anything that is not a list item
}

func sections(body []string) []section {
	out := []section{{}}
	open, gap := false, "" // inside an entry, and after a blank line in it
	for i, l := range body {
		s := &out[len(out)-1]
		switch {
		case strings.TrimSpace(l) == "":
			gap = "\n"
			continue
		case strings.HasPrefix(l, "### "):
			out = append(out, section{name: strings.TrimSpace(l[4:]), at: i, end: i + 1})
			open = false
			continue
		case strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "* "):
			s.entries = append(s.entries, strings.TrimRight(l, " \t"))
			open = true
		case open && (gap == "" || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t")):
			s.entries[len(s.entries)-1] += gap + "\n" + strings.TrimRight(l, " \t")
		default:
			s.other += l + "\n"
			open = false
		}
		s.end, gap = i+1, ""
	}
	return out
}

func findSection(all []section, name string) int {
	return slices.IndexFunc(all, func(s section) bool { return strings.EqualFold(s.name, name) })
}

func sameText(a, b []string) bool {
	return strings.TrimSpace(strings.Join(a, "\n")) == strings.TrimSpace(strings.Join(b, "\n"))
}

// NewEntries lists what was added to [Unreleased] between two versions of a
// changelog. It is false if anything else in the file changed too.
func NewEntries(old, new string) ([]Entry, bool) {
	a, b := cutChangelog(old), cutChangelog(new)
	if !sameText(a.before, b.before) || !sameText(a.after, b.after) {
		return nil, false
	}
	had, out := sections(a.body), []Entry{}
	for _, s := range sections(b.body) {
		var was section
		if i := findSection(had, s.name); i >= 0 {
			was = had[i]
			had = slices.Delete(had, i, i+1)
		}
		if s.other != was.other {
			return nil, false
		}
		left := slices.Clone(was.entries)
		for _, e := range s.entries {
			if i := slices.Index(left, e); i >= 0 {
				left = slices.Delete(left, i, i+1)
			} else {
				out = append(out, Entry{s.name, e})
			}
		}
		if len(left) > 0 {
			return nil, false // reworded or removed
		}
	}
	return out, len(had) == 0
}

// The order Keep a Changelog lists its headings in.
var groupOrder = []string{"added", "changed", "deprecated", "removed", "fixed", "security"}

func groupRank(name string) int {
	if i := slices.Index(groupOrder, strings.ToLower(name)); i >= 0 {
		return i
	}
	return len(groupOrder)
}

// AddEntries puts entries at the end of their group under [Unreleased].
func AddEntries(src string, add []Entry) string {
	c := cutChangelog(src)
	c.body = slices.Clone(c.body) // the parts share one array
	for _, e := range add {
		all, text := sections(c.body), strings.Split(e.Text, "\n")
		if i := findSection(all, e.Group); i >= 0 {
			if slices.Contains(all[i].entries, e.Text) {
				continue
			}
			if len(all[i].entries) == 0 {
				text = append([]string{""}, text...)
			}
			c.body = slices.Insert(c.body, all[i].end, text...)
			continue
		}
		text = append([]string{"### " + e.Group, ""}, text...)
		at := all[len(all)-1].end
		later := slices.IndexFunc(all[1:], func(s section) bool { return groupRank(s.name) > groupRank(e.Group) })
		if later >= 0 {
			at, text = all[later+1].at, append(text, "")
		} else {
			text = append([]string{""}, text...)
		}
		c.body = slices.Insert(c.body, at, text...)
	}
	if c.heading == "" {
		c.heading = "## [Unreleased]"
		if n := len(c.before); n > 0 && c.before[n-1] != "" {
			c.before = append(slices.Clone(c.before), "")
		}
	}
	if n := len(c.body); n > 0 && c.body[n-1] != "" {
		c.body = append(c.body, "") // before the next heading, or the end of the file
	}
	out := strings.Join(slices.Concat(c.before, []string{c.heading}, c.body, c.after), "\n")
	if strings.Contains(src, "\r\n") {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out
}

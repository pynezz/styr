package project

import (
	"strings"
	"testing"
)

const logHead = "# Changelog\n\nNotes.\n\n"

func TestChangelogLinesFindTheirPlace(t *testing.T) {
	cases := map[string]struct{ base, theirs, ours, want string }{
		"both start the section": {
			"## [Unreleased]\n\n## [0.1.0]\n\n### Added\n\n- First.\n",
			"## [Unreleased]\n\n### Added\n\n- Mine.\n\n## [0.1.0]\n\n### Added\n\n- First.\n",
			"## [Unreleased]\n\n### Added\n\n- Theirs.\n\n## [0.1.0]\n\n### Added\n\n- First.\n",
			"## [Unreleased]\n\n### Added\n\n- Theirs.\n- Mine.\n\n## [0.1.0]\n\n### Added\n\n- First.\n"},
		"headings keep their order": {
			"## [Unreleased]\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n### Added\n\n- A.\n\n### Security\n\n- S.\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n### Fixed\n\n- F.\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n### Added\n\n- A.\n\n### Fixed\n\n- F.\n\n### Security\n\n- S.\n\n## [0.1.0]\n"},
		"released meanwhile": {
			"## [Unreleased]\n\n### Added\n\n- One.\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n### Added\n\n- One.\n- Late.\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n## [0.2.0]\n\n### Added\n\n- One.\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n### Added\n\n- Late.\n\n## [0.2.0]\n\n### Added\n\n- One.\n\n## [0.1.0]\n"},
		"released without a new section": {
			"## [Unreleased]\n\n- One.\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n- One.\n- Late.\n\n## [0.1.0]\n",
			"## [0.2.0]\n\n- One.\n\n## [0.1.0]\n",
			"## [Unreleased]\n\n- Late.\n\n## [0.2.0]\n\n- One.\n\n## [0.1.0]\n"},
		"long entries and links": {
			"## [Unreleased]\n\n### Fixed\n\n- Old.\n\n[Unreleased]: https://example.invalid\n",
			"## [Unreleased]\n\n### Fixed\n\n- New\n  over two lines.\n\n  And a paragraph.\n- Old.\n\n[Unreleased]: https://example.invalid\n",
			"## [Unreleased]\n\n### Fixed\n\n- Old.\n- Other.\n\n[Unreleased]: https://example.invalid\n",
			"## [Unreleased]\n\n### Fixed\n\n- Old.\n- Other.\n- New\n  over two lines.\n\n  And a paragraph.\n\n[Unreleased]: https://example.invalid\n"},
		"already there": {
			"## [Unreleased]\n", "## [Unreleased]\n\n### Added\n\n- A.\n", "## [Unreleased]\n\n### Added\n\n- A.\n- B.\n", "## [Unreleased]\n\n### Added\n\n- A.\n- B.\n"},
		"no blank lines": {
			"## [Unreleased]\n## [0.1.0]\n", "## [Unreleased]\n### Added\n- A.\n## [0.1.0]\n", "## [Unreleased]\n## [0.2.0]\n## [0.1.0]\n",
			"## [Unreleased]\n\n### Added\n\n- A.\n\n## [0.2.0]\n## [0.1.0]\n"},
	}
	for name, c := range cases {
		for _, eol := range []string{"\n", "\r\n"} {
			e, ok := NewEntries(logHead+c.base, strings.ReplaceAll(logHead+c.theirs, "\n", eol))
			if !ok || len(e) == 0 {
				t.Errorf("%s: %v %v", name, e, ok)
				continue
			}
			if got := AddEntries(strings.ReplaceAll(logHead+c.ours, "\n", eol), e); got != strings.ReplaceAll(logHead+c.want, "\n", eol) {
				t.Errorf("%s:\ngot  %q\nwant %q", name, got, logHead+c.want)
			}
		}
	}
}

func TestOnlyAddedLinesAreMoved(t *testing.T) {
	base := logHead + "## [Unreleased]\n\n### Added\n\n- One.\n- Two.\n\n## [0.1.0]\n\n- First.\n"
	for name, edit := range map[string][2]string{
		"reworded":        {"- Two.", "- Two, but better."},
		"removed":         {"- Two.\n", ""},
		"moved":           {"- Two.\n", "\n### Fixed\n\n- Two.\n"},
		"old release":     {"- First.", "- First.\n- Forgot this."},
		"intro":           {"Notes.", "Other notes."},
		"text in between": {"### Added\n", "### Added\n\nA word first.\n"},
		"now a release":   {"## [Unreleased]", "## [0.2.0]"},
	} {
		if e, ok := NewEntries(base, strings.Replace(base, edit[0], edit[1], 1)); ok {
			t.Errorf("%s was seen as adding %q", name, e)
		}
	}
	if e, ok := NewEntries(base, base); !ok || len(e) != 0 {
		t.Error(e, ok)
	}
	if _, ok := NewEntries("", base); ok {
		t.Error("a new file is not an added line")
	}
}

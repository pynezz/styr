package project

import (
	"reflect"
	"testing"
)

func TestQuestionsInThePlan(t *testing.T) {
	src := "# Plan\n\n- Is this one? Default: no, wrong section\n\n## Open questions\n\n" +
		"- Should it work offline? Default: Yes, everything stays on the phone.\n" +
		"- Which **database**? (Default: SQLite)\n" +
		"- Who pays?\n  - **Default:** Nobody,\n    for now\n" +
		"- [x] Already settled? Default: yes\n" +
		"- [ ] What is it called? Went with Kettle.\n" +
		"- **Hosting:** a small box at home\n" +
		"- **Which licence?** MIT\n" +
		"- Something about colours\n" +
		"<!-- - Hidden? Default: yes -->\n" +
		"```\n- In code? Default: yes\n```\n\n" +
		"### Later\n\n1. Numbered? Default: fine\n\n" +
		"## Decisions\n\n- Not this? Default: no\n"
	want := []Question{
		{"Should it work offline?", "Yes, everything stays on the phone."},
		{"Which database?", "SQLite"},
		{"Who pays?", "Nobody, for now"},
		{"What is it called?", "Went with Kettle."},
		{"Hosting", "a small box at home"},
		{"Which licence?", "MIT"},
		{"Something about colours", ""},
		{"Numbered?", "fine"},
	}
	if got := parseQuestions(src); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestPlansWithoutQuestions(t *testing.T) {
	for _, src := range []string{"", "# Plan\n\n- [ ] ship it\n", "## Open questions\n\nNone.\n", "## Open questions\n\n- None for now.\n"} {
		if got := parseQuestions(src); len(got) != 0 {
			t.Errorf("%q: %+v", src, got)
		}
	}
}

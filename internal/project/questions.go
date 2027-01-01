package project

import (
	"regexp"
	"strings"

	"github.com/pynezz/styr/internal/gitx"
)

// Question is something the plan leaves open, with what is assumed until
// somebody says otherwise.
type Question struct {
	Text    string `json:"text"`
	Default string `json:"default"`
}

// maxQuestions is how many are read. Nobody fills in a longer form.
const maxQuestions = 20

var (
	headingRe  = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	openRe     = regexp.MustCompile(`(?i)\bopen questions?\b`)
	itemRe     = regexp.MustCompile(`^(\s*)(?:[-*+]|\d+[.)])\s+(.*)$`)
	tickRe     = regexp.MustCompile(`^\[([ xX])\]\s+`)
	defaultRe  = regexp.MustCompile(`(?i)[\s(*_]*\bdefault(?: answer)?[*_]*\s*:[*_]*\s*`)
	boldRe     = regexp.MustCompile(`^\*\*([^*]+?):?\*\*:?\s*(.*)$`)
	nothingRe  = regexp.MustCompile(`(?i)^(none|nothing|n/a)\b.{0,20}$`)
	commentsRe = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// Questions lists what is under "Open questions" in PLAN.md.
func Questions(r *gitx.Repo) []Question {
	b, ok := readSmall(r, "PLAN.md", 1<<20)
	if !ok {
		return []Question{}
	}
	return parseQuestions(string(b))
}

func parseQuestions(src string) []Question {
	out := []Question{}
	src = commentsRe.ReplaceAllString(strings.ReplaceAll(src, "\r\n", "\n"), "")
	item, level, fence := "", 0, false // level of the heading we are under, 0 for none
	done := func() {
		if q, ok := parseQuestion(item); ok && len(out) < maxQuestions {
			out = append(out, q)
		}
		item = ""
	}
	for _, l := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		if h := headingRe.FindStringSubmatch(l); h != nil {
			done()
			if level == 0 || len(h[1]) <= level {
				level = 0
				if openRe.MatchString(h[2]) {
					level = len(h[1])
				}
			}
			continue
		}
		if level == 0 {
			continue
		}
		m := itemRe.FindStringSubmatch(l)
		switch {
		case m != nil && (len(m[1]) < 2 || item == ""):
			done()
			item = m[2]
		case m != nil: // a list inside the item, usually the default on its own line
			item += " " + m[2]
		case strings.TrimSpace(l) == "":
		case item != "" && (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t")):
			item += " " + strings.TrimSpace(l)
		default:
			done()
		}
	}
	done()
	return out
}

// parseQuestion splits "Question? Default: answer". Plans are also written by
// hand and by older versions of styr, so what follows a question mark counts as
// the default too.
func parseQuestion(s string) (Question, bool) {
	s = strings.TrimSpace(s)
	if t := tickRe.FindStringSubmatch(s); t != nil {
		if t[1] != " " {
			return Question{}, false // somebody ticked it off
		}
		s = s[len(t[0]):]
	}
	var q Question
	if at := defaultRe.FindStringIndex(s); at != nil && at[0] > 0 {
		q = Question{s[:at[0]], s[at[1]:]}
		if strings.Contains(s[at[0]:at[1]], "(") {
			q.Default = strings.TrimSuffix(strings.TrimSpace(q.Default), ")")
		}
	} else if i := strings.Index(s, "?"); i >= 0 {
		q = Question{s[:i+1], strings.TrimLeft(s[i+1:], "*_ ")}
	} else if b := boldRe.FindStringSubmatch(s); b != nil {
		q = Question{b[1], b[2]}
	} else {
		q.Text = s
	}
	plain := func(s string) string { return oneLine(strings.ReplaceAll(s, "**", "")) }
	q.Text, q.Default = plain(q.Text), strings.TrimLeft(plain(q.Default), "-–—→: ")
	return q, q.Text != "" && !nothingRe.MatchString(q.Text)
}

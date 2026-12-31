package project

import (
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pynezz/styr/internal/gitx"
)

// Doc is a Markdown file worth showing.
type Doc struct {
	Path  string `json:"path"`
	Title string `json:"title"`
	Kind  string `json:"kind"` // readme, agents, plan, decision, changelog, security, doc
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

func readSmall(r *gitx.Repo, rel string, limit int64) ([]byte, bool) {
	full, err := r.SafePath(rel)
	if err != nil {
		return nil, false
	}
	st, err := os.Stat(full)
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, false
	}
	b, err := os.ReadFile(full)
	return b, err == nil
}

func classify(p string) string {
	low := strings.ToLower(p)
	base := path.Base(low)
	switch {
	case base == "readme.md":
		return "readme"
	case base == "agents.md" || base == "claude.md" || base == "agents.override.md":
		return "agents"
	case base == "changelog.md" || base == "changes.md" || base == "history.md":
		return "changelog"
	case base == "security.md":
		return "security"
	case strings.Contains(low, "decision") || strings.Contains(low, "/adr"):
		return "decision"
	case base == "plan.md" || base == "plans.md" || base == "roadmap.md" || base == "todo.md" || base == "tasks.md" ||
		strings.Contains("/"+low, "/plans/") || strings.Contains("/"+low, "/specs/"):
		return "plan"
	}
	return "doc"
}

// Docs lists the Markdown files of the project, without the task files.
func Docs(r *gitx.Repo, files []string) []Doc {
	out := []Doc{}
	bd := BacklogDir(r) + "/"
	for _, p := range files {
		if !strings.EqualFold(path.Ext(p), ".md") || strings.HasPrefix(p, bd+"tasks/") || strings.HasPrefix(p, bd+"completed/") ||
			strings.HasPrefix(p, bd+"archive/") || strings.Contains("/"+p, "/node_modules/") || strings.Contains("/"+p, "/vendor/") {
			continue
		}
		b, ok := readSmall(r, p, 1<<20)
		if !ok {
			continue
		}
		d := Doc{Path: p, Title: path.Base(p), Kind: classify(p)}
		fence := false
		titled := false
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "```") {
				fence = !fence
			}
			if fence {
				continue
			}
			if !titled && strings.HasPrefix(l, "# ") {
				d.Title, titled = strings.TrimSpace(l[2:]), true
			}
			if c := checkRe.FindStringSubmatch(l); c != nil {
				d.Total++
				if c[1] != " " {
					d.Done++
				}
			}
		}
		out = append(out, d)
		if len(out) >= 500 {
			break
		}
	}
	rank := map[string]int{"readme": 0, "agents": 1, "plan": 2, "changelog": 3, "security": 4, "decision": 5, "doc": 6}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if rank[a.Kind] != rank[b.Kind] {
			return rank[a.Kind] < rank[b.Kind]
		}
		if da, db := strings.Count(a.Path, "/"), strings.Count(b.Path, "/"); da != db {
			return da < db
		}
		return a.Path < b.Path
	})
	return out
}

// Release is one section of a Keep a Changelog file.
type Release struct {
	Version string              `json:"version"`
	Date    string              `json:"date,omitempty"`
	Groups  map[string][]string `json:"groups"`
}

var releaseRe = regexp.MustCompile(`^## +\[?([^\]\s]+)\]?(?:\([^)]*\))?(?:\s*[-–—(]\s*(\d{4}-\d{2}-\d{2})\)?)?`)

// Changelog parses the project's changelog, if it has one.
func Changelog(r *gitx.Repo) (string, []Release) {
	for _, name := range []string{"CHANGELOG.md", "Changelog.md", "changelog.md", "docs/CHANGELOG.md", "CHANGES.md", "HISTORY.md"} {
		b, ok := readSmall(r, name, 4<<20)
		if !ok {
			continue
		}
		out := []Release{}
		group := "Changed"
		for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
			switch {
			case strings.HasPrefix(l, "### "):
				group = strings.TrimSpace(l[4:])
			case strings.HasPrefix(l, "## "):
				if m := releaseRe.FindStringSubmatch(l); m != nil {
					out = append(out, Release{Version: m[1], Date: m[2], Groups: map[string][]string{}})
					group = "Changed"
				}
			case len(out) > 0 && (strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "* ")):
				g := out[len(out)-1].Groups
				g[group] = append(g[group], strings.TrimSpace(l[2:]))
			}
		}
		return name, out
	}
	return "", []Release{}
}

// Commit is one entry of the history.
type Commit struct {
	Hash    string `json:"hash"`
	Short   string `json:"short"`
	Author  string `json:"author"`
	Time    int64  `json:"time"`
	Subject string `json:"subject"`
	Refs    string `json:"refs,omitempty"`
	Type    string `json:"type,omitempty"` // Conventional Commits type
	Files   int    `json:"files"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
}

var ccRe = regexp.MustCompile(`^([a-z]+)(\([^)]*\))?!?: `)

// Commits returns recent history, newest first.
func Commits(r *gitx.Repo, n int) ([]Commit, error) {
	out := []Commit{}
	if !r.HasHead() {
		return out, nil
	}
	b, err := r.Bytes("log", "-n", strconv.Itoa(n), "--no-color", "--no-ext-diff", "--no-textconv", "--shortstat",
		"--format=%x01%H%x00%h%x00%an%x00%at%x00%D%x00%s%x00")
	if err != nil {
		return nil, err
	}
	for _, rec := range strings.Split(string(b), "\x01")[1:] {
		f := strings.Split(rec, "\x00")
		if len(f) < 7 {
			continue
		}
		at, _ := strconv.ParseInt(f[3], 10, 64)
		c := Commit{Hash: f[0], Short: f[1], Author: f[2], Time: at, Refs: f[4], Subject: f[5]}
		if m := ccRe.FindStringSubmatch(c.Subject); m != nil {
			c.Type = m[1]
		}
		for _, part := range strings.Split(f[6], ",") {
			w := strings.Fields(part)
			if len(w) < 2 {
				continue
			}
			v, _ := strconv.Atoi(w[0])
			switch {
			case strings.HasPrefix(w[1], "file"):
				c.Files = v
			case strings.HasPrefix(w[1], "insertion"):
				c.Added = v
			case strings.HasPrefix(w[1], "deletion"):
				c.Deleted = v
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// Activity counts commits per day for the last days, oldest first.
func Activity(r *gitx.Repo, days int) []int {
	out := make([]int, days)
	if !r.HasHead() {
		return out
	}
	s, err := r.Line("log", "--since="+strconv.Itoa(days+1)+".days", "--format=%ad", "--date=format-local:%Y-%m-%d")
	if err != nil {
		return out
	}
	y, m, d := time.Now().Date()
	today := time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	for _, l := range strings.Fields(s) {
		t, err := time.Parse("2006-01-02", l)
		if err != nil {
			continue
		}
		ago := int(today.Sub(t.Add(12*time.Hour)).Hours() / 24)
		if ago >= 0 && ago < days {
			out[days-1-ago]++
		}
	}
	return out
}

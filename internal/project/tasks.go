// Package project reads and writes the files a repository already uses to
// describe itself. There is no database: git and Markdown are the record.
package project

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pynezz/styr/internal/gitx"
)

// Check is one "- [ ] text" item.
type Check struct {
	Done bool   `json:"done"`
	Text string `json:"text"`
}

// Task is one Markdown file in Backlog.md's layout.
type Task struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Status    string   `json:"status"`
	Priority  string   `json:"priority,omitempty"`
	Assignee  []string `json:"assignee"`
	Labels    []string `json:"labels"`
	DependsOn []string `json:"dependencies"`
	Milestone string   `json:"milestone,omitempty"`
	Created   string   `json:"created,omitempty"`
	Updated   string   `json:"updated,omitempty"`
	Body      string   `json:"body"`
	Checks    []Check  `json:"checks"`
	Path      string   `json:"path"`
	Completed bool     `json:"completed"` // moved to completed/
	Version   string   `json:"version"`   // of the file, see Patch
}

// Board is the set of tasks and the columns they can be in.
type Board struct {
	Dir      string   `json:"dir"`
	Statuses []string `json:"statuses"`
	Tasks    []Task   `json:"tasks"`
}

// maxTask is the largest task file that is read, in bytes.
const maxTask = 1 << 20

var defaultStatuses = []string{"To Do", "In Progress", "Done"}

// BacklogDir finds the task folder, preferring what already exists.
func BacklogDir(r *gitx.Repo) string {
	for _, d := range []string{"backlog", ".backlog"} {
		if st, err := os.Stat(filepath.Join(r.Dir, d)); err == nil && st.IsDir() {
			return d
		}
	}
	return "backlog"
}

type config struct {
	name     string
	statuses []string
	prefix   string
	initial  string
}

func readConfig(r *gitx.Repo) config {
	c := config{statuses: defaultStatuses, prefix: "task"}
	dir := BacklogDir(r)
	for _, p := range []string{dir + "/config.yml", dir + "/config.yaml", "backlog.config.yml"} {
		full, err := r.SafePath(p)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		m := parseYAML(string(b))
		if s := m.list("statuses"); len(s) > 0 {
			c.statuses = s
		}
		if s := m.str("task_prefix"); regexp.MustCompile(`^[A-Za-z]+$`).MatchString(s) {
			c.prefix = s
		}
		c.initial = m.str("default_status")
		c.name = m.str("project_name")
		break
	}
	if c.initial == "" {
		c.initial = c.statuses[0]
	}
	return c
}

var checkRe = regexp.MustCompile(`^\s*[-*] \[([ xX])\] (?:#\d+ )?(.*)$`)

func parseTask(path string, src []byte) Task {
	front, body := splitFrontmatter(string(src))
	m := parseYAML(front)
	t := Task{ID: m.str("id"), Title: m.str("title"), Status: m.str("status"), Priority: strings.ToLower(m.str("priority")),
		Assignee: m.list("assignee"), Labels: m.list("labels"), DependsOn: m.list("dependencies"),
		Milestone: m.str("milestone"), Created: m.str("created_date"), Updated: m.str("updated_date"),
		Body: strings.TrimSpace(body), Path: path, Checks: []Check{}, Version: fmt.Sprintf("%.8x", sha256.Sum256(src))}
	for _, l := range strings.Split(body, "\n") {
		if c := checkRe.FindStringSubmatch(l); c != nil {
			t.Checks = append(t.Checks, Check{Done: c[1] != " ", Text: strings.TrimSpace(c[2])})
		}
	}
	if t.Title == "" {
		t.Title = strings.TrimSuffix(filepath.Base(path), ".md")
	}
	return t
}

// ReadBoard loads every task.
func ReadBoard(r *gitx.Repo) (Board, error) {
	cfg := readConfig(r)
	dir := BacklogDir(r)
	b := Board{Dir: dir, Statuses: append([]string{}, cfg.statuses...), Tasks: []Task{}}
	known := map[string]bool{}
	for _, s := range b.Statuses {
		known[s] = true
	}
	for _, sub := range []string{"tasks", "completed"} {
		names, _ := filepath.Glob(filepath.Join(r.Dir, dir, sub, "*.md"))
		for _, n := range names {
			rel := filepath.ToSlash(filepath.Join(dir, sub, filepath.Base(n)))
			full, err := r.SafePath(rel)
			if err != nil {
				continue
			}
			st, err := os.Stat(full)
			if err != nil || !st.Mode().IsRegular() || st.Size() > maxTask {
				continue
			}
			src, err := os.ReadFile(full)
			if err != nil {
				return b, err
			}
			t := parseTask(rel, src)
			if t.ID == "" {
				continue
			}
			t.Completed = sub == "completed"
			if t.Status == "" {
				t.Status = cfg.initial
			}
			if !known[t.Status] {
				known[t.Status] = true
				b.Statuses = append(b.Statuses, t.Status)
			}
			b.Tasks = append(b.Tasks, t)
		}
	}
	sort.SliceStable(b.Tasks, func(i, j int) bool { return idLess(b.Tasks[i].ID, b.Tasks[j].ID) })
	return b, nil
}

var numRe = regexp.MustCompile(`\d+`)

func idLess(a, b string) bool {
	x, y := numRe.FindAllString(a, -1), numRe.FindAllString(b, -1)
	for i := 0; i < len(x) && i < len(y); i++ {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m < n
		}
	}
	return len(x) < len(y)
}

// Find returns the task with the given id, ignoring case.
func (b Board) Find(id string) (Task, bool) {
	for _, t := range b.Tasks {
		if strings.EqualFold(t.ID, id) {
			return t, true
		}
	}
	return Task{}, false
}

// One is Find for when it matters which task you get.
func (b Board) One(id string) (Task, error) {
	var out Task
	for _, t := range b.Tasks {
		if !strings.EqualFold(t.ID, id) {
			continue
		}
		if out.ID != "" {
			return Task{}, fmt.Errorf("there are two tasks called %s, give one of them a new number first", t.ID)
		}
		out = t
	}
	if out.ID == "" {
		return Task{}, errors.New("no such task")
	}
	return out, nil
}

func slug(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' || r == '.':
			return r
		case unicode.IsSpace(r) || r == '-' || r == '/' || r == '\\' || r == ':':
			return '-'
		}
		return -1
	}, s)
	s = strings.Trim(regexp.MustCompile(`-+`).ReplaceAllString(s, "-"), "-.")
	if rs := []rune(s); len(rs) > 60 {
		s = strings.TrimRight(string(rs[:60]), "-.")
	}
	if s == "" {
		s = "untitled"
	}
	return s
}

func now() string { return time.Now().Format("2006-01-02 15:04") }

// NewTask is the input for CreateTask.
type NewTask struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Status      string   `json:"status"`
	Priority    string   `json:"priority"`
	Labels      []string `json:"labels"`
	Acceptance  []string `json:"acceptance"`
	DependsOn   []string `json:"dependencies"`
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// nextNumber is the first task number nothing uses, archived tasks included.
func nextNumber(r *gitx.Repo) (int, error) {
	dir := BacklogDir(r)
	next := 1
	b, err := ReadBoard(r)
	if err != nil {
		return 0, err
	}
	ids := []string{}
	for _, t := range b.Tasks {
		ids = append(ids, t.ID)
	}
	archived, _ := filepath.Glob(filepath.Join(r.Dir, dir, "archive", "tasks", "*.md"))
	for _, a := range archived {
		ids = append(ids, strings.SplitN(filepath.Base(a), " ", 2)[0])
	}
	for _, id := range ids {
		if n, err := strconv.Atoi(strings.SplitN(numRe.FindString(id)+" ", " ", 2)[0]); err == nil && n >= next {
			next = n + 1
		}
	}
	return next, nil
}

// TaskGuide shows an agent exactly how a task file looks in this project.
func TaskGuide(r *gitx.Repo) (string, error) {
	cfg := readConfig(r)
	n, err := nextNumber(r)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`Tasks are Markdown files in %[1]s/tasks/. The next free number is %[2]d. The first file would be
"%[1]s/tasks/%[3]s-%[2]d - Short-title.md" and look exactly like this:

---
id: %[4]s-%[2]d
title: 'Short title'
status: %[5]s
assignee: []
created_date: %[6]s
labels: []
dependencies: []
priority: high
---

## Description

What to do and why, in a few sentences.

## Acceptance Criteria

- [ ] #1 Something that can be checked
- [ ] #2 Something else that can be checked

priority is high, medium or low. dependencies lists ids, for example [%[4]s-%[2]d].
`, BacklogDir(r), n, strings.ToLower(cfg.prefix), strings.ToUpper(cfg.prefix), quoteYAML(cfg.initial), quoteYAML(now())), nil
}

// CreateTask writes a new task file with the next free number.
func CreateTask(r *gitx.Repo, in NewTask) (Task, error) {
	in.Title = oneLine(in.Title)
	if in.Title == "" {
		return Task{}, errors.New("a task needs a title")
	}
	cfg := readConfig(r)
	if in.Status == "" {
		in.Status = cfg.initial
	}
	b, err := ReadBoard(r)
	if err != nil {
		return Task{}, err
	}
	if err := checkDependencies(b, Task{}, in.DependsOn); err != nil {
		return Task{}, err
	}
	dir := BacklogDir(r)
	next, err := nextNumber(r)
	if err != nil {
		return Task{}, err
	}
	id := fmt.Sprintf("%s-%d", strings.ToUpper(cfg.prefix), next)
	var s strings.Builder
	fmt.Fprintf(&s, "---\nid: %s\ntitle: %s\nstatus: %s\nassignee: []\ncreated_date: %s\nlabels: %s\ndependencies: %s\n",
		id, quoteYAML(in.Title), quoteYAML(in.Status), quoteYAML(now()), yamlList(in.Labels), yamlList(in.DependsOn))
	if p := strings.ToLower(in.Priority); p == "low" || p == "medium" || p == "high" {
		fmt.Fprintf(&s, "priority: %s\n", p)
	}
	s.WriteString("---\n\n## Description\n\n<!-- SECTION:DESCRIPTION:BEGIN -->\n")
	s.WriteString(strings.TrimSpace(in.Description))
	s.WriteString("\n<!-- SECTION:DESCRIPTION:END -->\n")
	if len(in.Acceptance) > 0 {
		s.WriteString("\n## Acceptance Criteria\n\n<!-- AC:BEGIN -->\n")
		for i, a := range in.Acceptance {
			fmt.Fprintf(&s, "- [ ] #%d %s\n", i+1, oneLine(a))
		}
		s.WriteString("<!-- AC:END -->\n")
	}
	rel := fmt.Sprintf("%s/tasks/%s-%d - %s.md", dir, strings.ToLower(cfg.prefix), next, slug(in.Title))
	full, err := r.SafePath(rel)
	if err != nil {
		return Task{}, err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return Task{}, err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return Task{}, err
	}
	_, err = f.WriteString(s.String())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return parseTask(rel, []byte(s.String())), err
}

// Patch changes a task in place, leaving every other byte of the file alone.
type Patch struct {
	Status    *string   `json:"status"`
	Check     *int      `json:"check"` // index of a checklist item to toggle
	Title     *string   `json:"title"`
	Priority  *string   `json:"priority"` // empty for none
	Labels    *[]string `json:"labels"`
	DependsOn *[]string `json:"dependencies"`
	Body      *string   `json:"body"`    // everything below the frontmatter
	Version   string    `json:"version"` // the Task.Version that Body was edited from
}

// checkDependencies refuses ids that are not on the board, because nothing
// would ever wait for them. Ones the task already had may stay.
func checkDependencies(b Board, t Task, ids []string) error {
	for _, id := range ids {
		if strings.EqualFold(id, t.ID) {
			return errors.New("a task cannot wait for itself")
		}
		_, ok := b.Find(id)
		for _, had := range t.DependsOn {
			ok = ok || strings.EqualFold(had, id)
		}
		if !ok {
			return fmt.Errorf("there is no task %q to wait for", id)
		}
	}
	return nil
}

// UpdateTask applies a patch.
func UpdateTask(r *gitx.Repo, id string, p Patch) (Task, error) {
	b, err := ReadBoard(r)
	if err != nil {
		return Task{}, err
	}
	t, err := b.One(id)
	if err != nil {
		return Task{}, err
	}
	full, err := r.SafePath(t.Path)
	if err != nil {
		return t, err
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		return t, err
	}
	src := string(raw)
	if p.Status != nil {
		valid := false
		for _, s := range b.Statuses {
			valid = valid || s == *p.Status
		}
		if !valid {
			return t, fmt.Errorf("unknown status %q", *p.Status)
		}
		src = setField(src, "status", quoteYAML(*p.Status))
	}
	if p.Title != nil {
		if oneLine(*p.Title) == "" {
			return t, errors.New("a task needs a title")
		}
		src = setField(src, "title", quoteYAML(*p.Title))
	}
	if p.Priority != nil {
		switch *p.Priority {
		case "", "low", "medium", "high":
			src = setField(src, "priority", *p.Priority)
		default:
			return t, fmt.Errorf("unknown priority %q", *p.Priority)
		}
	}
	if p.Labels != nil {
		src = setField(src, "labels", yamlList(*p.Labels))
	}
	if p.DependsOn != nil {
		if err := checkDependencies(b, t, *p.DependsOn); err != nil {
			return t, err
		}
		src = setField(src, "dependencies", yamlList(*p.DependsOn))
	}
	if p.Body != nil {
		if p.Version != parseTask(t.Path, raw).Version {
			return t, errors.New("the task changed on disk since you opened it; open it again and redo your edit")
		}
		src = setBody(src, *p.Body)
	}
	if src != string(raw) {
		src = setField(src, "updated_date", quoteYAML(now()))
	}
	if p.Check != nil {
		lines := strings.Split(src, "\n")
		start := len(lines) - len(strings.Split(bodyOf(src), "\n"))
		n := 0
		for i := max(start, 0); i < len(lines); i++ {
			m := checkRe.FindStringSubmatchIndex(strings.TrimSuffix(lines[i], "\r"))
			if m == nil {
				continue
			}
			if n == *p.Check {
				mark := "x"
				if lines[i][m[2]:m[3]] != " " {
					mark = " "
				}
				lines[i] = lines[i][:m[2]] + mark + lines[i][m[3]:]
				break
			}
			n++
		}
		src = strings.Join(lines, "\n")
	}
	if len(src) > maxTask {
		return t, errors.New("that is too much text for one task")
	}
	if err := gitx.WriteFile(full, []byte(src), 0o644); err != nil {
		return t, err
	}
	nt := parseTask(t.Path, []byte(src))
	nt.Completed = t.Completed
	if nt.Status == "" {
		nt.Status = t.Status
	}
	return nt, nil
}

// Renumber gives a task the next free number. Two branches that each add a task
// pick the same one, and git sees nothing wrong with that.
func Renumber(r *gitx.Repo, path string) (Task, error) {
	b, err := ReadBoard(r)
	if err != nil {
		return Task{}, err
	}
	i := slices.IndexFunc(b.Tasks, func(t Task) bool { return t.Path == path })
	if i < 0 {
		return Task{}, errors.New("no such task")
	}
	t := b.Tasks[i]
	if _, err := b.One(t.ID); err == nil {
		return t, fmt.Errorf("%s is the only one with that number", t.ID)
	}
	next, err := nextNumber(r)
	if err != nil {
		return t, err
	}
	from, err := r.SafePath(t.Path)
	if err != nil {
		return t, err
	}
	src, err := os.ReadFile(from)
	if err != nil {
		return t, err
	}
	prefix := readConfig(r).prefix
	rel := fmt.Sprintf("%s/%s-%d - %s.md", filepath.ToSlash(filepath.Dir(t.Path)), strings.ToLower(prefix), next, slug(t.Title))
	to, err := r.SafePath(rel)
	if err != nil {
		return t, err
	}
	if _, err := os.Lstat(to); err == nil {
		return t, fmt.Errorf("%s exists already", rel)
	}
	out := setField(string(src), "id", fmt.Sprintf("%s-%d", strings.ToUpper(prefix), next))
	if err := gitx.WriteFile(to, []byte(out), 0o644); err != nil {
		return t, err
	}
	nt := parseTask(rel, []byte(out))
	nt.Completed = t.Completed
	return nt, os.Remove(from)
}

func bodyOf(src string) string { _, b := splitFrontmatter(src); return b }

// setBody replaces everything below the frontmatter and keeps its line endings.
func setBody(src, body string) string {
	head := strings.TrimRight(strings.TrimSuffix(src, bodyOf(src)), "\r\n")
	s := strings.TrimSpace(head+"\n\n"+strings.TrimSpace(body)) + "\n"
	if strings.Contains(head, "\r\n") {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
	}
	return s
}

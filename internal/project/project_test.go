package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/gitx"
)

func repo(t *testing.T) *gitx.Repo {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestTaskRoundTrip(t *testing.T) {
	r := repo(t)
	a, err := CreateTask(r, NewTask{Title: "It's: a/b \"test\"", Acceptance: []string{"one", "two"}, Labels: []string{"x, y"}})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != "TASK-1" || a.Title != "It's: a/b \"test\"" || len(a.Checks) != 2 || a.Labels[0] != "x, y" {
		t.Fatalf("%+v", a)
	}
	status, one := "In Progress", 1
	if _, err := UpdateTask(r, "task-1", Patch{Status: &status}); err != nil {
		t.Fatal(err)
	}
	b, err := UpdateTask(r, "TASK-1", Patch{Check: &one})
	if err != nil || b.Status != status || b.Checks[0].Done || !b.Checks[1].Done {
		t.Fatalf("%v %+v", err, b)
	}
	c, _ := CreateTask(r, NewTask{Title: "next"})
	if c.ID != "TASK-2" {
		t.Fatal(c.ID)
	}
}

func TestEditKeepsTheRestOfTheFile(t *testing.T) {
	for name, eol := range map[string]string{"lf": "\n", "crlf": "\r\n"} {
		t.Run(name, func(t *testing.T) {
			r := repo(t)
			if _, err := CreateTask(r, NewTask{Title: "other"}); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(r.Dir, "backlog", "tasks", "task-7 - Old.md")
			src := strings.ReplaceAll("---\nid: TASK-7\ntitle: >-\n  Folded\n\n  title\nstatus: To Do\nlabels:\n  - a\n  - b\ndependencies:\n- TASK-99\npriority: high\nordinal: 1000 # mine\n---\n\nOld text\n\n- [x] #1 done\n", "\n", eol)
			if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			b, _ := ReadBoard(r)
			old, _ := b.Find("TASK-7")
			title, none, text := "It's new", "", "New text\n\n- [x] #1 done\n- [ ] #2 more"
			labels, deps := []string{"c"}, []string{"TASK-99", "task-1"}
			got, err := UpdateTask(r, "TASK-7", Patch{Title: &title, Priority: &none, Labels: &labels, DependsOn: &deps, Body: &text, Version: old.Version})
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != title || got.Priority != "" || strings.Join(got.Labels, "|") != "c" || strings.Join(got.DependsOn, "|") != "TASK-99|task-1" || len(got.Checks) != 2 || !got.Checks[0].Done || got.Version == old.Version {
				t.Fatalf("%+v", got)
			}
			raw, _ := os.ReadFile(file)
			want := strings.ReplaceAll("---\nid: TASK-7\ntitle: 'It''s new'\nstatus: To Do\nlabels: ['c']\ndependencies: ['TASK-99', 'task-1']\nordinal: 1000 # mine\nupdated_date: "+quoteYAML(got.Updated)+"\n---\n\nNew text\n\n- [x] #1 done\n- [ ] #2 more\n", "\n", eol)
			if string(raw) != want {
				t.Fatalf("got  %q\nwant %q", raw, want)
			}
		})
	}
}

func TestEditsThatAreRefusedChangeNothing(t *testing.T) {
	r := repo(t)
	a, err := CreateTask(r, NewTask{Title: "a", Description: "text"})
	if err != nil {
		t.Fatal(err)
	}
	blank, urgent, text, huge := " ", "urgent", "mine", strings.Repeat("x", maxTask)
	self, unknown := []string{"task-1"}, []string{"TASK-9"}
	for name, p := range map[string]Patch{
		"blank title":      {Title: &blank},
		"unknown priority": {Priority: &urgent},
		"waits for itself": {DependsOn: &self},
		"waits for nobody": {DependsOn: &unknown},
		"no version":       {Body: &text},
		"old version":      {Body: &text, Version: "0123456789abcdef"},
		"too large":        {Body: &huge, Version: a.Version},
	} {
		if _, err := UpdateTask(r, a.ID, p); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	b, _ := ReadBoard(r)
	if now, _ := b.Find(a.ID); now.Version != a.Version {
		t.Fatalf("%+v", now)
	}
	if _, err := CreateTask(r, NewTask{Title: "b", DependsOn: unknown}); err == nil {
		t.Error("a new task may wait for nobody")
	}
}

func TestTwoTasksWithOneNumber(t *testing.T) {
	r := repo(t)
	for _, title := range []string{"mine", "third"} {
		if _, err := CreateTask(r, NewTask{Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	// What a merge of two branches leaves behind.
	theirs := "backlog/tasks/task-1 - theirs.md"
	src := "---\nid: task-1\ntitle: 'theirs'\nstatus: To Do\nordinal: 5\n---\n\nText\n"
	if err := os.WriteFile(filepath.Join(r.Dir, theirs), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	done := "Done"
	if _, err := UpdateTask(r, "TASK-1", Patch{Status: &done}); err == nil {
		t.Fatal("changed one of two tasks without knowing which")
	}
	if _, err := Renumber(r, "backlog/tasks/task-2 - third.md"); err == nil {
		t.Error("renumbered a task that is alone with its number")
	}
	if _, err := Renumber(r, "README.md"); err == nil {
		t.Error("renumbered something that is not a task")
	}
	got, err := Renumber(r, theirs)
	if err != nil || got.ID != "TASK-3" || got.Path != "backlog/tasks/task-3 - theirs.md" {
		t.Fatalf("%v %+v", err, got)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Dir, got.Path)); string(b) != strings.Replace(src, "id: task-1", "id: TASK-3", 1) {
		t.Fatalf("%q", b)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, theirs)); err == nil {
		t.Error("the old file is still there")
	}
	if a, err := UpdateTask(r, "TASK-1", Patch{Status: &done}); err != nil || a.Title != "mine" {
		t.Fatal(err, a)
	}
}

func TestReadsBacklogMdFile(t *testing.T) {
	task := parseTask("x.md", []byte("---\nid: BACK-12.1\ntitle: >-\n  Folded\n  title\nstatus: Done\nassignee:\n  - '@a'\nlabels: [cli, 'web']\n---\n\n## Description\nHi\n"))
	if task.ID != "BACK-12.1" || task.Title != "Folded title" || task.Assignee[0] != "@a" || len(task.Labels) != 2 {
		t.Fatalf("%+v", task)
	}
}

func TestInitNeverOverwrites(t *testing.T) {
	r := repo(t)
	_ = os.WriteFile(filepath.Join(r.Dir, "README.md"), []byte("mine\n"), 0o644)
	_ = os.WriteFile(filepath.Join(r.Dir, ".gitignore"), []byte("dist/"), 0o644)
	made, err := Init(r)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(r.Dir, "README.md")); string(b) != "mine\n" {
		t.Fatal("overwrote README")
	}
	if b, _ := os.ReadFile(filepath.Join(r.Dir, ".gitignore")); !strings.HasPrefix(string(b), "dist/\n") {
		t.Fatalf("%q", b)
	}
	if len(made) == 0 || len(Missing(r)) != 0 {
		t.Fatal(made, Missing(r))
	}
	again, err := Init(r)
	if err != nil || len(again) != 0 {
		t.Fatal(again, err)
	}
	if _, rel := Changelog(r); len(rel) != 1 || rel[0].Groups["Added"][0] == "" {
		t.Fatalf("%+v", rel)
	}
}

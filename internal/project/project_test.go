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

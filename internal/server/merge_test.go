package server

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/agent"
)

// logging makes the stand-in agent do as it is told, and log it like everybody
// else. The job is a shell command.
func logging(t *testing.T, s *Server) (commit func(name, text string), git func(args ...string) string) {
	t.Helper()
	script := `#!/bin/sh
job=$(sed -n '/^## Job$/,$p' | tail -n +3)
eval "$job"
`
	if err := os.WriteFile(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "fake.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	git = func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = s.Repo.Dir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit = func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(s.Repo.Dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", name)
		git("commit", "-q", "-m", "change "+name)
	}
	return commit, git
}

const addLine = `printf '# Changelog\n\n## [Unreleased]\n\n### Added\n\n- %s.\n\n## [0.1.0]\n' "$n" > CHANGELOG.md`

func runJobs(t *testing.T, s *Server, h http.Handler, jobs ...string) []string {
	t.Helper()
	ids := []string{}
	for _, j := range jobs {
		b, _ := json.Marshal(agent.Options{Kind: "task", Runner: "fake", Prompt: j})
		w := call(h, "POST", "/api/runs", string(b))
		var run agent.Run
		if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil || w.Code != 200 {
			t.Fatal(w.Body)
		}
		ids = append(ids, run.ID)
	}
	s.Agents.Wait()
	return ids
}

func conflicts(t *testing.T, h http.Handler, id string) string {
	t.Helper()
	for _, r := range getState(t, h).Runs {
		if r.ID == id {
			if r.Status != agent.Review {
				t.Fatalf("%+v", r)
			}
			b, _ := json.Marshal(r.Conflicts)
			return string(b)
		}
	}
	t.Fatal("no run " + id)
	return ""
}

func TestAgentsShareTheChangelog(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0]\n")
	ids := runJobs(t, s, h, "n=one; echo hi > $n.txt; "+addLine, "n=two; echo hi > $n.txt; "+addLine, "n=three; echo hi > $n.txt; "+addLine)
	merge := func(id string) {
		t.Helper()
		if c := conflicts(t, h, id); c != "null" {
			t.Fatal("a warning about the changelog: " + c)
		}
		if w := call(h, "POST", "/api/runs/"+id+"/merge", "{}"); w.Code != 200 {
			t.Fatal(w.Body)
		}
		if out := git("status", "--porcelain"); out != "" {
			t.Fatal("left behind: " + out)
		}
		if p := strings.Fields(git("log", "-1", "--format=%P")); len(p) != 2 {
			t.Fatal("not a merge commit")
		}
	}
	merge(ids[0])
	merge(ids[1])
	// A release goes out while the third is still waiting.
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.2.0]\n\n### Added\n\n- one.\n- two.\n\n## [0.1.0]\n")
	merge(ids[2])
	b, _ := os.ReadFile(filepath.Join(s.Repo.Dir, "CHANGELOG.md"))
	if want := "# Changelog\n\n## [Unreleased]\n\n### Added\n\n- three.\n\n## [0.2.0]\n\n### Added\n\n- one.\n- two.\n\n## [0.1.0]\n"; string(b) != want {
		t.Fatalf("got:\n%s", b)
	}
	for _, n := range []string{"one.txt", "two.txt", "three.txt"} {
		if _, err := os.Stat(filepath.Join(s.Repo.Dir, n)); err != nil {
			t.Error(err)
		}
	}
}

func TestConflictsAreKnownBeforeMerging(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0]\n")
	commit("topsecretname.txt", "start\n")
	ids := runJobs(t, s, h, `n=one; for f in topsecret*.txt; do echo one > "$f"; done; `+addLine, `n=two; for f in topsecret*.txt; do echo two > "$f"; done; `+addLine, "echo hi > alone.txt")
	name := `"files":["topsecretname.txt"]`
	if a, b := conflicts(t, h, ids[0]), conflicts(t, h, ids[1]); a != `[{"with":"`+ids[1]+`",`+name+`}]` || b != `[{"with":"`+ids[0]+`",`+name+`}]` {
		t.Fatal(a, b)
	}
	if c := conflicts(t, h, ids[2]); c != "null" {
		t.Fatal(c)
	}
	if w := call(h, "POST", "/api/runs/"+ids[0]+"/merge", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if c := conflicts(t, h, ids[1]); c != `[{`+name+`}]` {
		t.Fatal(c)
	}
	// Work in progress survives the attempt.
	mine := filepath.Join(s.Repo.Dir, "mine.txt")
	_ = os.WriteFile(mine, []byte("mine"), 0o644)
	head := git("rev-parse", "HEAD")
	w := call(h, "POST", "/api/runs/"+ids[1]+"/merge", "{}")
	if w.Code == 200 || !strings.Contains(w.Body.String(), "merge conflict in CHANGELOG.md, topsecretname.txt, nothing was changed") {
		t.Fatal(w.Body)
	}
	if git("rev-parse", "HEAD") != head || git("status", "--porcelain") != "?? mine.txt" {
		t.Fatal(git("status"))
	}
	if b, _ := os.ReadFile(filepath.Join(s.Repo.Dir, ".git", "styr", "runs", ids[1], "run.json")); strings.Contains(string(b), "conflicts") {
		t.Fatal("conflicts were saved with the run")
	}
	// The name turns out to be private after all.
	call(h, "POST", "/api/guard/terms", `{"value":"topsecretname"}`)
	if c := conflicts(t, h, ids[1]); strings.Contains(c, "topsecretname") || !strings.Contains(c, ".txt") {
		t.Fatal(c)
	}
}

func TestAHookCanStillRefuseTheMerge(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0]\n")
	ids := runJobs(t, s, h, "n=one; "+addLine, "n=two; "+addLine)
	if w := call(h, "POST", "/api/runs/"+ids[0]+"/merge", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	hook := filepath.Join(s.Repo.Dir, ".git", "hooks", "commit-msg")
	_ = os.MkdirAll(filepath.Dir(hook), 0o755)
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho not today >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	head := git("rev-parse", "HEAD")
	if w := call(h, "POST", "/api/runs/"+ids[1]+"/merge", "{}"); w.Code == 200 || !strings.Contains(w.Body.String(), "not today") {
		t.Fatal(w.Body)
	}
	if git("rev-parse", "HEAD") != head || git("status", "--porcelain") != "" {
		t.Fatal(git("status"))
	}
	_ = os.Remove(hook)
	if w := call(h, "POST", "/api/runs/"+ids[1]+"/merge", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
}

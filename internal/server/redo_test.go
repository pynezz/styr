package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/agent"
)

// A job that changes the middle line, or settles the clash if there is one.
func middle(word, settle string) string {
	return "if grep -q '^<<<<<<< ' list.txt; then " + settle + "; else sed -i.bak 's/^b$/" + word + "/' list.txt && rm list.txt.bak; echo " + word + " > " + word + ".txt; n=" + word + "; " + addLine + "; fi"
}

func redo(t *testing.T, s *Server, h http.Handler, id string) agent.Run {
	t.Helper()
	w := call(h, "POST", "/api/runs/"+id+"/redo", "{}")
	var run agent.Run
	if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil || w.Code != 200 {
		t.Fatal(w.Body)
	}
	s.Agents.Wait()
	run, err := s.Agents.Get(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func refused(t *testing.T, h http.Handler, path, want string) {
	t.Helper()
	if w := call(h, "POST", path, "{}"); w.Code == 200 || !strings.Contains(w.Body.String(), want) {
		t.Errorf("%s: %s", path, w.Body)
	}
}

func TestRedoPutsTheWorkOnTopOfTheBranch(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0]\n")
	commit("list.txt", "a\nb\nc\n")
	fine := `printf 'a\none and two\nc\n' > list.txt`
	ids := runJobs(t, s, h, middle("one", "true"), middle("two", fine))
	refused(t, h, "/api/runs/"+ids[1]+"/redo", "it fits as it is")
	if w := call(h, "POST", "/api/runs/"+ids[0]+"/merge", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if c := conflicts(t, h, ids[1]); c != `[{"files":["list.txt"]}]` {
		t.Fatal(c)
	}
	again := redo(t, s, h, ids[1])
	if again.Status != agent.Review || again.Redoes != ids[1] || again.Base != git("rev-parse", "HEAD") {
		t.Fatalf("%+v", again)
	}
	if again.Level != agent.Normal {
		t.Fatalf("a clash is nobody's fault, but it went to %s", again.Level)
	}
	refused(t, h, "/api/runs/"+ids[1]+"/redo", "somebody is on it already")
	if c := conflicts(t, h, again.ID); c != "null" {
		t.Fatal(c)
	}
	if w := call(h, "POST", "/api/runs/"+again.ID+"/merge", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	for name, want := range map[string]string{
		"list.txt":     "a\none and two\nc\n",
		"two.txt":      "two\n", // carried over, the second agent never wrote it
		"CHANGELOG.md": "# Changelog\n\n## [Unreleased]\n\n### Added\n\n- one.\n- two.\n\n## [0.1.0]\n",
	} {
		if b, _ := os.ReadFile(filepath.Join(s.Repo.Dir, name)); string(b) != want {
			t.Errorf("%s: %q", name, b)
		}
	}
	old, err := s.Agents.Get(ids[1])
	if err != nil || old.Status != agent.Replaced || old.Branch != "" {
		t.Fatalf("%+v", old)
	}
	if out := git("branch", "--list", "styr/*"); out != "" {
		t.Fatal("branches left behind: " + out)
	}
}

func TestRedoThatFailsLeavesTheFirstAttempt(t *testing.T) {
	s, h := newServer(t)
	commit, _ := logging(t, s)
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0]\n")
	commit("list.txt", "a\nb\nc\n")
	id := runJobs(t, s, h, middle("one", `if [ -e "$STYR_CONFIG_DIR/better" ]; then echo ok > list.txt; else sed -i.bak '/^>>>>>>> /d' list.txt; rm list.txt.bak; fi`))[0]
	commit("list.txt", "a\nB\nc\n")
	bad := redo(t, s, h, id)
	if bad.Status != agent.Failed || bad.Note != "it left conflict markers in list.txt" {
		t.Fatalf("%+v", bad)
	}
	_ = os.WriteFile(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "better"), nil, 0o600)
	good := redo(t, s, h, id)
	if good.Status != agent.Review {
		t.Fatalf("%+v", good)
	}
	// Thrown away, so the first attempt is what is left.
	if w := call(h, "POST", "/api/runs/"+good.ID+"/discard", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if c := conflicts(t, h, id); c != `[{"files":["list.txt"]}]` {
		t.Fatal(c)
	}
}

func TestRedoRefusesWhatAnAgentCannotSee(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("logo.png", "\x00\x01")
	id := runJobs(t, s, h, `printf '\000\002' > logo.png`)[0]
	commit("logo.png", "\x00\x03")
	refused(t, h, "/api/runs/"+id+"/redo", "logo.png clashes and is not text")
	if runs := getState(t, h).Runs; len(runs) != 1 || runs[0].Status != agent.Review {
		t.Fatalf("%+v", runs)
	}
	if out := git("worktree", "list"); strings.Count(out, "\n") != 1 {
		t.Fatal("a worktree was left behind: " + out)
	}
}

// What the agent is told, with the file one side deleted.
func TestRedoExplainsTheClash(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("list.txt", "a\nb\nc\n")
	commit("gone.txt", "x\n")
	script := "#!/bin/sh\ncat > \"$STYR_CONFIG_DIR/prompt\"\nif grep -q '^## What clashes' \"$STYR_CONFIG_DIR/prompt\"; then echo ok > list.txt; else echo mine > list.txt; echo y > gone.txt; fi\n"
	_ = os.WriteFile(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "fake.sh"), []byte(script), 0o755)
	id := runJobs(t, s, h, "tidy the list")[0]
	commit("list.txt", "theirs\n")
	git("rm", "-q", "gone.txt")
	git("commit", "-q", "-m", "gone")
	if r := redo(t, s, h, id); r.Status != agent.Review {
		t.Fatalf("%+v", r)
	}
	b, _ := os.ReadFile(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "prompt"))
	for _, want := range []string{"The job below is already done", "Merge conflict in list.txt", "gone.txt deleted in HEAD", "## Job\n\ntidy the list"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the prompt lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "Carry out the job below") {
		t.Error("told to do the job again")
	}
}

func TestTheCoordinatorKnowsWhatIsUnderWay(t *testing.T) {
	s, h := newServer(t)
	commit, _ := logging(t, s)
	commit("list.txt", "a\n")
	ask := func() string {
		text, err := Context(s.Repo, s.Agents, agent.Options{Kind: "coordinator"})
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := ask(); strings.Contains(text, "under way") {
		t.Fatal(text)
	}
	id := runJobs(t, s, h, "echo mine > list.txt; echo x > new.txt")[0]
	if text := ask(); !strings.Contains(text, "## Work already under way\n\n- echo mine > list.txt; echo x > new.txt (done, not merged yet, changes list.txt, new.txt)\n") {
		t.Fatal(text)
	}
	if w := call(h, "POST", "/api/runs/"+id+"/merge", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if text := ask(); strings.Contains(text, "under way") {
		t.Fatal(text)
	}
}

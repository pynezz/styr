package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pynezz/styr/internal/agent"
)

// onHost is a stand-in for Podman that runs the command right here, in the
// folder it was asked to mount.
func onHost(t *testing.T, h http.Handler, command string) (log string) {
	t.Helper()
	bin := t.TempDir()
	log = filepath.Join(bin, "log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n[ \"$1\" = run ] || exit 0\nfor a; do case $a in *:/work) tree=${a%:/work} ;; esac; last=$a; done\ncd \"$tree\" && exec sh -c \"$last\"\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	recipe(t, h, command)
	return log
}

func recipe(t *testing.T, h http.Handler, command string) {
	t.Helper()
	b, _ := json.Marshal(agent.Recipe{Image: "localhost/mine:dev", Command: command})
	if w := call(h, "PUT", "/api/tests", string(b)); w.Code != 200 {
		t.Fatal(w.Body)
	}
}

func press(t *testing.T, h http.Handler, path string) {
	t.Helper()
	if w := call(h, "POST", path, "{}"); w.Code != 200 {
		t.Fatal(path, w.Body)
	}
}

func nothingLeft(t *testing.T, git func(...string) string, log string) {
	t.Helper()
	if out := git("worktree", "list"); strings.Contains(out, "-test") {
		t.Error("the tested copy was left behind: " + out)
	}
	b := strings.Split(strings.TrimSpace(read(t, log)), "\n")
	if last := b[len(b)-1]; strings.HasPrefix(last, "run ") {
		t.Error("nobody cleaned up after: " + last)
	}
}

func TestOnlyWhatPassesGoesIn(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0]\n")
	commit("limit", "10\n")
	commit("value", "5\n")
	// Fine by itself, and fine for git, but not together with what comes next.
	ids := runJobs(t, s, h, "n=nine; echo 9 > value; "+addLine, "n=other; echo x > other; "+addLine)
	commit("limit", "7\n")
	log := onHost(t, h, `echo "value $(cat value), limit $(cat limit), topsecretname"; [ "$(cat value)" -lt "$(cat limit)" ]`)
	call(h, "POST", "/api/guard/terms", `{"value":"topsecretname"}`)

	head := git("rev-parse", "HEAD")
	press(t, h, "/api/runs/"+ids[0]+"/merge")
	s.Agents.Wait()
	run, _ := s.Agents.Get(ids[0])
	if run.Status != agent.Review || run.Tested == nil || run.Tested.OK || run.Tested.Head != head || !strings.HasPrefix(run.Tested.Text, "value 9, limit 7") {
		t.Fatalf("%+v %+v", run, run.Tested)
	}
	if w := call(h, "GET", "/api/state", ""); strings.Contains(w.Body.String(), `limit 7, topsecretname`) || strings.Contains(read(t, filepath.Join(s.Repo.Dir, ".git/styr/runs", ids[0], "run.json")), "limit 7, topsecretname") {
		t.Fatal("a term got out through the test output")
	}
	if git("rev-parse", "HEAD") != head || git("status", "--porcelain") != "" {
		t.Fatal("it went in anyway: " + git("status"))
	}
	nothingLeft(t, git, log)

	press(t, h, "/api/runs/"+ids[1]+"/merge")
	s.Agents.Wait()
	if run, _ = s.Agents.Get(ids[1]); run.Status != agent.Merged || !run.Tested.OK || run.Tested.Text == "" {
		t.Fatalf("%+v %+v", run, run.Tested)
	}
	if got := read(t, filepath.Join(s.Repo.Dir, "CHANGELOG.md")); !strings.Contains(got, "- other.") || git("status", "--porcelain") != "" {
		t.Fatal(got)
	}
	nothingLeft(t, git, log)

	// It is still up to the person.
	press(t, h, "/api/runs/"+ids[0]+"/merge-untested")
	if got := read(t, filepath.Join(s.Repo.Dir, "value")); got != "9\n" {
		t.Fatal(got)
	}
	// Turned off again.
	recipe(t, h, "")
	if st := getState(t, h); st.Tests != nil {
		t.Fatalf("%+v", st.Tests)
	}
}

func TestWhatIsTestedIsWhatGoesIn(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("CHANGELOG.md", "# Changelog\n\n## [Unreleased]\n\n## [0.1.0]\n")
	ids := runJobs(t, s, h, "n=one; echo 1 > one; "+addLine, "n=two; echo 2 > two; "+addLine)
	press(t, h, "/api/runs/"+ids[0]+"/merge")
	seen := filepath.Join(t.TempDir(), "seen")
	onHost(t, h, "cp -r . '"+seen+"'")
	press(t, h, "/api/runs/"+ids[1]+"/merge")
	s.Agents.Wait()
	for _, f := range strings.Fields(git("ls-files")) {
		if a, b := read(t, filepath.Join(seen, f)), read(t, filepath.Join(s.Repo.Dir, f)); a != b {
			t.Errorf("%s was tested as %q but is now %q", f, a, b)
		}
	}
	if got := git("log", "-1", "--format=%s"); got != "Merge agent run "+ids[1] {
		t.Fatal(got)
	}
}

func TestAnAgentFixesWhatFails(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("limit", "10\n")
	job := `if grep -q '^## What fails' "$STYR_CONFIG_DIR/prompt"; then echo 6 > value; else echo 9 > value; fi`
	script := "#!/bin/sh\ncat > \"$STYR_CONFIG_DIR/prompt\"\n" + job + "\n"
	_ = os.WriteFile(filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "fake.sh"), []byte(script), 0o755)
	id := runJobs(t, s, h, "set the value")[0]
	commit("limit", "7\n")
	onHost(t, h, `echo "limit is $(cat limit)"; [ "$(cat value)" -lt "$(cat limit)" ]`)
	refused(t, h, "/api/runs/"+id+"/redo", "it fits as it is")
	press(t, h, "/api/runs/"+id+"/merge")
	s.Agents.Wait()
	fix := redo(t, s, h, id)
	if fix.Status != agent.Review {
		t.Fatalf("%+v", fix)
	}
	if first, _ := s.Agents.Get(id); first.Level != agent.Normal || fix.Level != agent.Heavy {
		t.Fatalf("it was too much at %s, and tried again at %s", first.Level, fix.Level)
	}
	prompt := read(t, filepath.Join(os.Getenv("STYR_CONFIG_DIR"), "prompt"))
	if !strings.Contains(prompt, "limit is 7") || !strings.Contains(prompt, "Do not remove, skip or loosen a test") || strings.Contains(prompt, "## What clashes") {
		t.Fatal(prompt)
	}
	press(t, h, "/api/runs/"+fix.ID+"/merge")
	s.Agents.Wait()
	if fix, _ = s.Agents.Get(fix.ID); fix.Status != agent.Merged {
		t.Fatalf("%+v %+v", fix, fix.Tested)
	}
	if old, _ := s.Agents.Get(id); old.Status != agent.Replaced || git("branch", "--list", "styr/*") != "" {
		t.Fatalf("%+v", old)
	}
	thrown := runJobs(t, s, h, "set the value")[0]
	press(t, h, "/api/runs/"+thrown+"/discard")
	press(t, h, "/api/runs/"+id+"/discard") // tidying up afterwards changes nothing
	want := []agent.Tally{{Runner: "fake", Level: agent.Normal, Failed: 1, Discarded: 1}, {Runner: "fake", Level: agent.Heavy, Merged: 1}}
	if got := s.Agents.Scores(); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestThingsHappenWhileTestsRun(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	commit("a", "1\n")
	ids := runJobs(t, s, h, "echo 2 > b", "echo 3 > c")
	open := filepath.Join(t.TempDir(), "go")
	log := onHost(t, h, "echo started; while [ ! -e '"+open+"' ]; do sleep 0.02; done")
	begun := func(n int) {
		t.Helper()
		for range 500 {
			if b, _ := os.ReadFile(log); strings.Count("\n"+string(b), "\nrun ") >= n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the tests never started")
	}

	// Stopped by the person.
	press(t, h, "/api/runs/"+ids[0]+"/merge")
	begun(1)
	refused(t, h, "/api/runs/"+ids[1]+"/merge", "one at a time")
	refused(t, h, "/api/runs/"+ids[0]+"/merge", "waiting for review")
	refused(t, h, "/api/runs/"+ids[0]+"/merge-untested", "waiting for review")
	refused(t, h, "/api/runs/"+ids[0]+"/discard", "stop the run first")
	press(t, h, "/api/runs/"+ids[0]+"/stop")
	s.Agents.Wait()
	if run, _ := s.Agents.Get(ids[0]); run.Status != agent.Review || run.Tested != nil || run.Note != "the tests were stopped" {
		t.Fatalf("%+v", run)
	}
	nothingLeft(t, git, log)

	// Somebody commits in the meantime, so this is no longer what was tested.
	press(t, h, "/api/runs/"+ids[0]+"/merge")
	begun(2)
	commit("a", "9\n")
	head := git("rev-parse", "HEAD")
	_ = os.WriteFile(open, nil, 0o600)
	s.Agents.Wait()
	if run, _ := s.Agents.Get(ids[0]); run.Status != agent.Review || !run.Tested.OK || !strings.Contains(run.Note, "moved on") || git("rev-parse", "HEAD") != head {
		t.Fatalf("%+v", run)
	}
	press(t, h, "/api/runs/"+ids[0]+"/merge")
	s.Agents.Wait()
	if run, _ := s.Agents.Get(ids[0]); run.Status != agent.Merged {
		t.Fatalf("%+v", run)
	}
}

func TestStyrDiesDuringTheTests(t *testing.T) {
	s, h := newServer(t)
	_, git := logging(t, s)
	id := runJobs(t, s, h, "echo 2 > b")[0]
	log := onHost(t, h, "true")
	// As it would look on disk.
	file := filepath.Join(s.Repo.Dir, ".git", "styr", "runs", id, "run.json")
	run, _ := s.Agents.Get(id)
	run.Status, run.PID, run.Tested = agent.Testing, 1<<30, &agent.TestResult{Started: 1}
	b, _ := json.Marshal(run)
	_ = os.WriteFile(file, b, 0o600)
	later := time.Now().Add(time.Second)
	_ = os.Chtimes(file, later, later)
	if run, _ = s.Agents.Get(id); run.Status != agent.Review || run.Note != "styr stopped before the tests were done" {
		t.Fatalf("%+v", run)
	}
	press(t, h, "/api/runs/"+id+"/merge")
	s.Agents.Wait()
	if run, _ = s.Agents.Get(id); run.Status != agent.Merged {
		t.Fatalf("%+v", run)
	}
	nothingLeft(t, git, log)
}

func TestHowToTestIsForThePersonToSay(t *testing.T) {
	s, h := newServer(t)
	commit, git := logging(t, s)
	onHost(t, h, "true")
	for _, img := range []string{"", "-v", "--privileged", "dir:/etc", "/etc", "a b"} {
		b, _ := json.Marshal(agent.Recipe{Image: img, Command: "true"})
		if w := call(h, "PUT", "/api/tests", string(b)); w.Code == 200 {
			t.Errorf("%q was taken for an image", img)
		}
	}
	if st := getState(t, h); st.Tests == nil || st.Tests.Image != "localhost/mine:dev" || git("status", "--porcelain") != "" {
		t.Fatalf("%+v", st.Tests)
	}
	commit("package.json", `{"scripts":{"test":"node --test"}}`)
	if got := getState(t, h).Suggested; got != (agent.Recipe{Image: "docker.io/library/node:24", Command: "npm install && npm test", Network: true}) {
		t.Errorf("%+v", got)
	}
	commit("go.mod", "module x\n\ngo 1.24.0\n")
	if got := getState(t, h).Suggested; got != (agent.Recipe{Image: "docker.io/library/golang:1.24", Command: "go test ./..."}) {
		t.Errorf("%+v", got)
	}
}

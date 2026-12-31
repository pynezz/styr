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

// waitingServer is styr started in a folder that is not a repository. The fake
// agent runs the given shell script in its worktree.
func waitingServer(t *testing.T, script string) (*Server, http.Handler, string) {
	t.Helper()
	conf, home := t.TempDir(), t.TempDir()
	gitconfig := filepath.Join(conf, "gitconfig")
	_ = os.WriteFile(gitconfig, []byte("[user]\n\tname = t\n\temail = t@example.invalid\n[init]\n\tdefaultBranch = main\n"), 0o600)
	for k, v := range map[string]string{"STYR_CONFIG_DIR": conf, "STYR_CACHE_DIR": t.TempDir(), "GIT_CONFIG_GLOBAL": gitconfig, "GIT_CONFIG_SYSTEM": os.DevNull, "HOME": home} {
		t.Setenv(k, v)
	}
	fake := filepath.Join(conf, "fake.sh")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ncat > \"$STYR_TEST_PROMPT\"\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STYR_TEST_PROMPT", filepath.Join(conf, "prompt"))
	cfg, _ := json.Marshal(map[string]any{"fake": map[string]any{"name": "Fake", "command": []string{fake}}})
	_ = os.WriteFile(filepath.Join(conf, "runners.json"), cfg, 0o600)
	dir := filepath.Join(home, "thing")
	_ = os.Mkdir(dir, 0o755)
	// The hooks call this path. The real one is not installed on every machine.
	bin := filepath.Join(conf, "styr")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	s := NewWaiting(dir, "tok", "test", bin)
	t.Cleanup(s.Close)
	return s, s.Handler(), conf
}

func begin(t *testing.T, h http.Handler, body string) started {
	t.Helper()
	w := call(h, "POST", "/api/start", body)
	var out started
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	return out
}

func getState(t *testing.T, h http.Handler) State {
	t.Helper()
	w := call(h, "GET", "/api/state", "")
	var st State
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	return st
}

func read(t *testing.T, p ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(p...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const goodTask = `mkdir -p backlog/tasks
printf -- "---\nid: TASK-1\ntitle: 'First'\nstatus: 'To Do'\n---\n\n- [ ] #1 it works\n" > "backlog/tasks/task-1 - First.md"
printf '# Plan\n\n- [ ] ship it\n' > PLAN.md
`

func TestStartFromNothing(t *testing.T) {
	s, h, conf := waitingServer(t, goodTask)
	if st := getState(t, h); !st.Waiting || !st.Fresh || st.Subfolder || st.Name != "thing" {
		t.Fatalf("%+v", st)
	}
	if w := call(h, "GET", "/api/guard", ""); w.Code == 200 {
		t.Fatal("the project does not exist yet")
	}
	if _, err := os.Stat(filepath.Join(s.dir, ".git")); err == nil {
		t.Fatal("wrote before anyone asked")
	}
	if w := call(h, "POST", "/api/start", `{"name":"  "}`); w.Code == 200 {
		t.Fatal("a project needs a name")
	}
	out := begin(t, h, `{"name":"Tea Timer","purpose":"Steeps tea {{NAME}} right.","runner":"fake"}`)
	if out.Note != "" || out.Run == "" {
		t.Fatalf("%+v", out)
	}
	s.Agents.Wait()
	run, _ := s.Agents.Get(out.Run)
	if run.Status != agent.Merged {
		t.Fatalf("setup should finish on its own: %+v", run)
	}
	st := getState(t, h)
	if st.Waiting || st.Fresh || st.Name != "Tea Timer" || len(st.Board.Tasks) != 1 || len(st.Dirty) != 0 || len(st.Hooks.Missing) != 0 {
		t.Fatalf("%+v", st)
	}
	if r := read(t, s.Repo.Dir, "README.md"); !strings.HasPrefix(r, "# Tea Timer\n") || !strings.Contains(r, "Steeps tea {{NAME}} right.") {
		t.Fatal(r)
	}
	p := read(t, conf, "prompt")
	for _, want := range []string{"Set up Tea Timer", "Steeps tea", "backlog/tasks/", "TASK-1"} {
		if !strings.Contains(p, want) {
			t.Errorf("the agent was not told %q", want)
		}
	}
}

func TestSetupThatTouchesOtherFilesWaitsForReview(t *testing.T) {
	for name, script := range map[string]string{
		"code":       goodTask + "echo hi > main.sh\n",
		"executable": goodTask + "chmod +x PLAN.md\n",
		"link":       "rm README.md; ln -s /etc/hostname README.md\n",
		"deletion":   "rm README.md\n",
		"hidden":     "mkdir -p .claude/commands; echo hi > .claude/commands/x.md\n",
		"nested":     "mkdir -p backlog/tasks/x; echo hi > backlog/tasks/x/y.md\n",
	} {
		t.Run(name, func(t *testing.T) {
			s, h, _ := waitingServer(t, script)
			out := begin(t, h, `{"name":"x","runner":"fake"}`)
			s.Agents.Wait()
			if run, _ := s.Agents.Get(out.Run); run.Status != agent.Review {
				t.Fatalf("%+v", run)
			}
		})
	}
}

func TestStartWithoutAnAgent(t *testing.T) {
	s, h, _ := waitingServer(t, "")
	if out := begin(t, h, `{"name":"Solo"}`); out.Run != "" || out.Note != "" {
		t.Fatalf("%+v", out)
	}
	if st := getState(t, h); st.Fresh || st.Head == "" || len(st.Runs) != 0 {
		t.Fatalf("%+v", st)
	}
	if n, _ := s.Repo.Line("rev-list", "--count", "HEAD"); n != "1" {
		t.Fatal(n)
	}
}

func TestStartInHomeMakesAFolder(t *testing.T) {
	s, h, _ := waitingServer(t, "")
	s.dir = filepath.Dir(s.dir)
	if st := getState(t, h); !st.Subfolder || st.Name != "" {
		t.Fatalf("%+v", st)
	}
	_ = os.MkdirAll(filepath.Join(s.dir, "taken", "stuff"), 0o755)
	if w := call(h, "POST", "/api/start", `{"name":"Taken"}`); w.Code == 200 {
		t.Fatal("used a folder that was not empty")
	}
	begin(t, h, `{"name":"../My App"}`)
	if want := filepath.Join(s.dir, "my-app"); filepath.Base(s.Repo.Dir) != "my-app" || read(t, want, "README.md") == "" {
		t.Fatal(s.Repo.Dir)
	}
	if _, err := os.Stat(filepath.Join(s.dir, ".git")); err == nil {
		t.Fatal("the home folder became a repository")
	}
}

func TestStartLeavesExistingWorkAlone(t *testing.T) {
	s, h, _ := waitingServer(t, "")
	git := func(a ...string) string {
		c := exec.Command("git", a...)
		c.Dir = s.dir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatal(a, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) { _ = os.WriteFile(filepath.Join(s.dir, name), []byte(text), 0o644) }
	git("init", "-q")
	write("README.md", "# Mine\n")
	write("AGENTS.md", "agents\n")
	write("app.py", "print()\n")
	git("add", "README.md", "AGENTS.md")
	git("commit", "-q", "-m", "mine")
	write("AGENTS.md", "half finished\n")
	git("add", "app.py")
	begin(t, h, `{"name":"Other name","purpose":"p"}`)
	if read(t, s.dir, "README.md") != "# Mine\n" || read(t, s.dir, "AGENTS.md") != "half finished\n" {
		t.Fatal("existing files changed")
	}
	if got := git("show", "--name-only", "--format=", "HEAD"); strings.Contains(got, "app.py") || strings.Contains(got, "AGENTS.md") || !strings.Contains(got, "PLAN.md") {
		t.Fatal(got)
	}
	if git("diff", "--cached", "--name-only") != "app.py" {
		t.Fatal("staged work was lost")
	}
}

func TestStartKeepsPrivateTermsOut(t *testing.T) {
	s, h := newServer(t)
	call(h, "POST", "/api/guard/terms", `{"value":"topsecretname","label":"client"}`)
	out := begin(t, h, `{"name":"x","purpose":"An app for topsecretname","runner":"fake"}`)
	if out.Run != "" || !strings.Contains(out.Note, "client") || strings.Contains(out.Note, "topsecretname") {
		t.Fatalf("%+v", out)
	}
	if n, _ := s.Repo.Line("rev-list", "--count", "HEAD"); n != "1" {
		t.Fatal("it was committed")
	}
}

func TestStartWithoutAGitIdentity(t *testing.T) {
	_, h, conf := waitingServer(t, "")
	_ = os.WriteFile(filepath.Join(conf, "gitconfig"), []byte("[user]\n\tuseConfigOnly = true\n"), 0o600)
	out := begin(t, h, `{"name":"x","runner":"fake"}`)
	if !strings.Contains(out.Note, "git config") {
		t.Fatalf("%+v", out)
	}
	_ = os.WriteFile(filepath.Join(conf, "gitconfig"), []byte("[user]\n\tname = t\n\temail = t@example.invalid\n"), 0o600)
	if out = begin(t, h, `{"name":"x"}`); out.Note != "" || getState(t, h).Head == "" {
		t.Fatalf("a second try should work: %+v", out)
	}
}

func TestStartWhenSigningFails(t *testing.T) {
	_, h, conf := waitingServer(t, "")
	_ = os.WriteFile(filepath.Join(conf, "gitconfig"), []byte("[user]\n\tname = t\n\temail = t@example.invalid\n[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = false\n"), 0o600)
	if out := begin(t, h, `{"name":"x","runner":"fake"}`); !strings.Contains(out.Note, "Unlock the key") {
		t.Fatalf("%+v", out)
	}
}

func TestPreviewShowsWorkInProgress(t *testing.T) {
	s, h, conf := waitingServer(t, goodTask+"touch \"$STYR_CONFIG_DIR/written\"\nwhile [ ! -e \"$STYR_CONFIG_DIR/go\" ]; do sleep 0.02; done\n")
	out := begin(t, h, `{"name":"x","runner":"fake"}`)
	for {
		if _, err := os.Stat(filepath.Join(conf, "written")); err == nil {
			break
		}
	}
	var p preview
	_ = json.Unmarshal(call(h, "GET", "/api/runs/"+out.Run+"/preview", "").Body.Bytes(), &p)
	if len(p.Tasks) != 1 || p.Tasks[0].Title != "First" || len(p.Docs) != 1 || p.Docs[0] != "PLAN.md" {
		t.Errorf("%+v", p)
	}
	_ = os.WriteFile(filepath.Join(conf, "go"), nil, 0o600)
	s.Agents.Wait()
}

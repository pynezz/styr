package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/agent"
	"github.com/pynezz/styr/internal/gitx"
	"github.com/pynezz/styr/internal/guard"
)

func newServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	conf := t.TempDir()
	t.Setenv("STYR_CONFIG_DIR", conf)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("STYR_CACHE_DIR", t.TempDir())
	// A custom runner stands in for a real agent.
	fake := filepath.Join(conf, "fake.sh")
	script := "#!/bin/sh\ncat > /dev/null\necho working\nif [ \"$STYR_KIND\" = write-docs ]; then echo topsecretname > leak.txt; elif [ \"$STYR_KIND\" = task ]; then echo hi > new.txt; fi\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"fake": map[string]any{"name": "Fake", "command": []string{fake}}})
	_ = os.WriteFile(filepath.Join(conf, "runners.json"), cfg, 0o600)

	dir := t.TempDir()
	for _, a := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.name", "t"}, {"config", "user.email", "t@example.invalid"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
		c := exec.Command("git", a...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
	}
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := guard.Open(r)
	m, err := agent.NewManager(r)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Repo: r, Store: st, Agents: m, Token: "tok", Version: "test", Bin: "styr"}
	return s, s.Handler()
}

func call(h http.Handler, method, path, body string, edit ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:4173"+path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "styr_4173", Value: "tok"})
	req.Header.Set("X-Styr", "1")
	for _, e := range edit {
		e(req)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestRequestsFromElsewhereAreRefused(t *testing.T) {
	_, h := newServer(t)
	cases := map[string]struct {
		edit func(*http.Request)
		code int
	}{
		"no cookie":    {func(r *http.Request) { r.Header.Del("Cookie") }, 401},
		"rebound host": {func(r *http.Request) { r.Host = "evil.example:4173" }, 403},
		"no header":    {func(r *http.Request) { r.Header.Del("X-Styr") }, 403},
		"other origin": {func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1:9999") }, 403},
	}
	for name, c := range cases {
		if w := call(h, "POST", "/api/init", "{}", c.edit); w.Code != c.code {
			t.Errorf("%s: got %d", name, w.Code)
		}
	}
}

func TestDocAccessIsConfined(t *testing.T) {
	s, h := newServer(t)
	outside := filepath.Join(t.TempDir(), "o.md")
	_ = os.WriteFile(outside, []byte("outside"), 0o644)
	_ = os.Symlink(outside, filepath.Join(s.Repo.Dir, "link.md"))
	for _, p := range []string{"../o.md", "/etc/passwd", "link.md", ".git/config", ".git/x.md"} {
		if w := call(h, "GET", "/api/doc?path="+p, ""); w.Code == 200 {
			t.Errorf("%s was served: %s", p, w.Body)
		}
	}
}

func TestTermValuesNeverReachTheBrowser(t *testing.T) {
	_, h := newServer(t)
	if w := call(h, "POST", "/api/guard/terms", `{"value":"topsecretname","label":"code"}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	for _, p := range []string{"/api/guard", "/api/state"} {
		if w := call(h, "GET", p, ""); w.Code != 200 || strings.Contains(w.Body.String(), "topsecretname") {
			t.Fatalf("%s: %d %s", p, w.Code, w.Body)
		}
	}
}

func TestAgentRunReviewAndMerge(t *testing.T) {
	s, h := newServer(t)
	call(h, "POST", "/api/guard/terms", `{"value":"topsecretname"}`)
	start := func(kind string) agent.Run {
		w := call(h, "POST", "/api/runs", `{"kind":"`+kind+`","runner":"fake","prompt":"do it"}`)
		var run agent.Run
		if err := json.Unmarshal(w.Body.Bytes(), &run); err != nil || w.Code != 200 {
			t.Fatal(w.Body)
		}
		s.Agents.Wait()
		run, _ = s.Agents.Get(run.ID)
		return run
	}
	leak := start("write-docs")
	if leak.Status != agent.Blocked {
		t.Fatalf("%+v", leak)
	}
	if w := call(h, "GET", "/api/runs/"+leak.ID+"/diff", ""); strings.Contains(w.Body.String(), "topsecretname") || !strings.Contains(w.Body.String(), "leak.txt") {
		t.Fatal(w.Body)
	}
	if w := call(h, "POST", "/api/runs/"+leak.ID+"/merge", "{}"); w.Code == 200 {
		t.Fatal("blocked run was merged")
	}
	ok := start("task")
	if ok.Status != agent.Review {
		t.Fatalf("%+v", ok)
	}
	if _, err := os.Stat(filepath.Join(s.Repo.Dir, "new.txt")); err == nil {
		t.Fatal("changes reached the working tree before merge")
	}
	if w := call(h, "POST", "/api/runs/"+ok.ID+"/merge", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if _, err := os.Stat(filepath.Join(s.Repo.Dir, "new.txt")); err != nil {
		t.Fatal("not merged")
	}
	if w := call(h, "POST", "/api/runs/"+leak.ID+"/discard", "{}"); w.Code != 200 {
		t.Fatal(w.Body)
	}
	out, _ := s.Repo.Line("branch", "--list", "styr/*")
	if out != "" {
		t.Fatal("branches left behind: " + out)
	}
}

// Two dashboards on the same repository, or a dashboard and `styr run`.
func TestRunsFollowAnotherStyr(t *testing.T) {
	s, h := newServer(t)
	m, err := agent.NewManager(s.Repo)
	if err != nil {
		t.Fatal(err)
	}
	run, err := m.Start(agent.Options{Kind: "task", Runner: "fake", Prompt: "do it"}, "")
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if st := getState(t, h); len(st.Runs) != 1 || st.Runs[0].Status != agent.Review {
		t.Fatalf("the new run did not show up: %+v", st.Runs)
	}
	if err := m.Merge(run.ID); err != nil {
		t.Fatal(err)
	}
	if st := getState(t, h); st.Runs[0].Status != agent.Merged {
		t.Fatalf("still %s", st.Runs[0].Status)
	}
	if err := m.Discard(run.ID); err != nil {
		t.Fatal(err)
	}
	if st := getState(t, h); len(st.Runs) != 0 {
		t.Fatalf("a discarded run is still listed: %+v", st.Runs)
	}
}

func TestRunOfAnotherLiveStyrIsLeftAlone(t *testing.T) {
	s, h := newServer(t)
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.Repo.Dir, ".git", "styr", "runs", "0123456789ab")
	_ = os.MkdirAll(dir, 0o700)
	b, _ := json.Marshal(agent.Run{ID: "0123456789ab", Status: agent.Running, PID: other.Process.Pid})
	_ = os.WriteFile(filepath.Join(dir, "run.json"), b, 0o600)
	if st := getState(t, h); len(st.Runs) != 1 || st.Runs[0].Status != agent.Running {
		t.Fatalf("%+v", st.Runs)
	}
	for _, action := range []string{"discard", "stop"} {
		if w := call(h, "POST", "/api/runs/0123456789ab/"+action, "{}"); w.Code == 200 {
			t.Error(action + " worked on a run another styr is following")
		}
	}
	_ = other.Process.Kill()
	_ = other.Wait()
	if st := getState(t, h); st.Runs[0].Status != agent.Stopped {
		t.Fatalf("its styr is gone, but it is still %s", st.Runs[0].Status)
	}
}

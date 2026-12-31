package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/agent"
)

func TestInstalledDependenciesAreNotCollected(t *testing.T) {
	s, h, _ := waitingServer(t, "")
	begin(t, h, `{"name":"x"}`)
	commit, git := logging(t, s)
	_ = os.MkdirAll(filepath.Join(s.Repo.Dir, "old", "node_modules"), 0o755)
	commit("old/node_modules/committed.js", "1")
	ids := runJobs(t, s, h,
		"echo 2 > old/node_modules/committed.js; echo '{}' > package.json; mkdir -p node_modules/a; echo x > node_modules/a/b.js",
		"mkdir -p node_modules/a; echo x > node_modules/a/b.js")
	run, _ := s.Agents.Get(ids[0])
	if got := git("diff", "--name-only", "HEAD", run.Branch); got != "old/node_modules/committed.js\npackage.json" {
		t.Error(got)
	}
	if run, _ := s.Agents.Get(ids[1]); run.Status != agent.Done {
		t.Errorf("%+v", run)
	}
}

func TestCommandsNeedPodman(t *testing.T) {
	s, h, conf := waitingServer(t, "")
	begin(t, h, `{"name":"x"}`)
	bin, log := t.TempDir(), filepath.Join(conf, "podman.log")
	for _, tool := range []string{"git", "sh", "cat"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.Symlink(p, filepath.Join(bin, tool))
	}
	script := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script("claude", `cat > /dev/null; echo '{"type":"result","result":"ok"}'`)
	t.Setenv("PATH", bin)

	job := `{"kind":"task","runner":"claude","prompt":"x","network":true}`
	if w := call(h, "POST", "/api/runs", job); w.Code == 200 || !strings.Contains(w.Body.String(), "Podman is not installed") {
		t.Fatal(w.Code, w.Body)
	}
	script("podman", "echo 'Error: machine is not running' >&2; exit 1")
	if w := call(h, "POST", "/api/runs", job); w.Code == 200 || !strings.Contains(w.Body.String(), "machine is not running") {
		t.Fatal(w.Code, w.Body)
	}
	script("podman", `echo "$*" >> '`+log+`'; [ "$1 $2" = "volume ls" ] && echo styr-volume; exit 0`)
	if w := call(h, "POST", "/api/runs", job); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	s.Agents.Wait()
	run := getState(t, h).Runs[0]
	if run.Status != agent.Done || !run.Commands || !run.Network {
		t.Errorf("%+v", run)
	}
	if got := read(t, log); !strings.Contains(got, "rm -f -i -t 0 styr-"+run.ID) || !strings.Contains(got, "volume rm -f styr-volume") {
		t.Error("the containers were left behind:\n" + got)
	}
}

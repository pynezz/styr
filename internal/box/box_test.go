package box

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const id = "0123456789ab"

// fakePodman puts a stand-in first in PATH. It notes its arguments and then
// runs the given shell script in the project folder.
func fakePodman(t *testing.T, script string) (tree, log string) {
	t.Helper()
	bin, tree := t.TempDir(), t.TempDir()
	log = filepath.Join(bin, "log")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + log + "'\n[ \"$1\" = run ] || exit 0\ncd '" + tree + "' || exit 1\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return tree, log
}

func files(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(root, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImage(t *testing.T) {
	for in, want := range map[string]string{
		"node:24":                         "docker.io/library/node:24",
		"grafana/grafana":                 "docker.io/grafana/grafana",
		"ghcr.io/astral-sh/uv:0.9-debian": "ghcr.io/astral-sh/uv:0.9-debian",
		"docker.io/library/node@sha256:" + strings.Repeat("a", 64): "docker.io/library/node@sha256:" + strings.Repeat("a", 64),
	} {
		if got, err := image(in); err != nil || got != want {
			t.Errorf("%s: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "-v", "--privileged", "localhost/mine", "evil.example/x", "evil.example:5000/x", "dir:/etc", "docker-archive:/tmp/x.tar", "oci:/x", "/etc", "../x", "node:24 --privileged", "docker.io//x", "Node"} {
		if got, err := image(in); err == nil {
			t.Errorf("%q became %q", in, got)
		}
	}
}

func TestDependenciesGoInVolumes(t *testing.T) {
	tree := t.TempDir()
	files(t, tree, "package.json", "web/app/package.json", "api/pyproject.toml", "php/composer.json", "php/vendor/a.php",
		"go/go.mod", "go/vendor/modules.txt", "old/package.json", "old/node_modules/committed.js", "a:b/package.json")
	if err := os.Symlink("/etc", filepath.Join(tree, "link")); err != nil {
		t.Fatal(err)
	}
	b, err := New(id, tree, false)
	if err != nil {
		t.Fatal(err)
	}
	args := b.args("img", "npm ci")
	mounts := []string{}
	for i, a := range args {
		if a == "-v" {
			from, to, _ := strings.Cut(args[i+1], ":")
			if from != tree && from != filepath.Join(tree, ".git") {
				if !strings.HasPrefix(from, "styr-"+id+"-") {
					t.Errorf("not a volume of this run: %s", args[i+1])
				}
				from = "volume"
			}
			mounts = append(mounts, from+" "+to)
		}
	}
	want := []string{tree + " /work", filepath.Join(tree, ".git") + " /work/.git:ro", "volume /home/box",
		"volume /work/node_modules", "volume /work/api/.venv", "volume /work/web/app/node_modules"}
	if !slices.Equal(mounts, want) {
		t.Errorf("got  %q\nwant %q", mounts, want)
	}
	line := strings.Join(args, " ")
	for _, s := range []string{"--cap-drop all", "no-new-privileges", "--network none", "--http-proxy=false"} {
		if !strings.Contains(line, s) {
			t.Errorf("missing %s", s)
		}
	}
	b.network = true
	if strings.Contains(strings.Join(b.args("img", "x"), " "), "--network none") {
		t.Error("downloads were allowed")
	}
}

func TestWhatLandsInTheProjectIsRemoved(t *testing.T) {
	tree, _ := fakePodman(t, `mkdir -p new/node_modules/x app/.venv && echo x > new/node_modules/x/y && echo x > app/.venv/z && echo x > lock`)
	files(t, tree, "old/node_modules/committed.js", "go/vendor/modules.txt")
	b, err := New(id, tree, true)
	if err != nil {
		t.Fatal(err)
	}
	text, failed := b.Run(context.Background(), "node:24", "npm i")
	if !failed || !strings.Contains(text, "app/.venv, new/node_modules") {
		t.Error(failed, text)
	}
	for f, want := range map[string]bool{"new/node_modules": false, "app/.venv": false, "lock": true, "old/node_modules/committed.js": true, "go/vendor/modules.txt": true} {
		if _, err := os.Stat(filepath.Join(tree, f)); (err == nil) != want {
			t.Errorf("%s: %v", f, err)
		}
	}
}

func TestSweepDoesNotFollowLinks(t *testing.T) {
	tree, elsewhere := t.TempDir(), t.TempDir()
	files(t, elsewhere, "node_modules/mine.js", "mine.js")
	for _, l := range []string{"dir", "node_modules"} {
		if err := os.Symlink(elsewhere, filepath.Join(tree, l)); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := Sweep(tree, nil); err != nil || len(out) > 0 {
		t.Error(out, err)
	}
	for _, f := range []string{"node_modules/mine.js", "mine.js"} {
		if _, err := os.Stat(filepath.Join(elsewhere, f)); err != nil {
			t.Error(err)
		}
	}
}

func TestLongOutputKeepsBothEnds(t *testing.T) {
	var out tail
	for range 10_000 {
		_, _ = out.Write([]byte("0123456789"))
	}
	_, _ = out.Write([]byte("the error"))
	s := out.String()
	if len(s) > headMax+lastMax+100 || !strings.HasPrefix(s, "0123") || !strings.HasSuffix(s, "the error") || !strings.Contains(s, "output cut") {
		t.Error(len(s))
	}
}

func TestServe(t *testing.T) {
	tree, log := fakePodman(t, "echo it works")
	b, err := New(id, tree, false)
	if err != nil {
		t.Fatal(err)
	}
	in, w := io.Pipe()
	r, out := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- b.Serve(in, out); out.Close() }()
	br := bufio.NewReader(r)
	ask := func(msg string) string {
		t.Helper()
		if _, err := io.WriteString(w, msg+"\n"); err != nil {
			t.Fatal(err)
		}
		line, err := br.ReadString('\n')
		if err != nil || !json.Valid([]byte(line)) {
			t.Fatal(line, err)
		}
		return line
	}
	for _, c := range [][2]string{
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, `"protocolVersion":"2025-06-18"`},
		{"{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/list\"}", `"name":"run"`},
		{`{"jsonrpc":"2.0","id":"x","method":"tools/call","params":{"name":"run","arguments":{"image":"node:24","command":"npm test"}}}`, `"text":"it works"`},
		{`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"run","arguments":{"image":"/","command":"ls"}}}`, `"isError":true`},
		{`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"other"}}`, `"error"`},
		{`{"jsonrpc":"2.0","id":6,"method":"resources/list"}`, `-32601`},
		{`nonsense`, `-32700`},
	} {
		if got := ask(c[0]); !strings.Contains(got, c[1]) {
			t.Errorf("%s\ngave %s", c[0], got)
		}
	}
	w.Close()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(log); strings.Count(string(b), "npm test") != 1 {
		t.Errorf("%s", b)
	}
}

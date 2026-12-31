package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pynezz/styr/internal/gitx"
)

func setup(t *testing.T) (*gitx.Repo, *Store) {
	t.Helper()
	t.Setenv("STYR_CONFIG_DIR", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.name", "t")
	git(t, dir, "config", "user.email", "t@example.invalid")
	r, err := gitx.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(r)
	if err != nil {
		t.Fatal(err)
	}
	return r, s
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return string(out)
}

func write(t *testing.T, r *gitx.Repo, name, body string) {
	t.Helper()
	p := filepath.Join(r.Dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func add(t *testing.T, s *Store, v, label string) {
	t.Helper()
	if _, err := s.Add(Term{Value: v, Label: label}, false); err != nil {
		t.Fatal(err)
	}
}

func staged(t *testing.T, s *Store) []Finding {
	t.Helper()
	f, err := s.Staged()
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestStagedFindsAndRedacts(t *testing.T) {
	r, s := setup(t)
	add(t, s, "Acme Widgets", "client")
	add(t, s, "hunter2hunter2", "")
	write(t, r, "a b/ünï.txt", "hello\nfor ACME   widgets use hunter2hunter2\n")
	git(t, r.Dir, "add", "-A")
	f := staged(t, s)
	if len(f) != 2 || f[0].Line != 2 || f[0].Path != "a b/ünï.txt" {
		t.Fatalf("%+v", f)
	}
	for _, x := range f {
		low := strings.ToLower(x.Excerpt + x.Label)
		if strings.Contains(low, "acme") || strings.Contains(low, "hunter2") {
			t.Fatalf("leaked in %q", x.Excerpt)
		}
	}
}

// Content that could confuse a diff parser or hide from it.
func TestStagedCannotBeDodged(t *testing.T) {
	r, s := setup(t)
	add(t, s, "topsecretname", "n")
	write(t, r, ".gitattributes", "*.dat -diff binary\n")
	write(t, r, "x.dat", "topsecretname\x00\n")
	write(t, r, "tricky.txt", "++ b/other\n-- a/other\n@@ -1 +1 @@\ntopsecretname\n")
	write(t, r, "topsecretname.md", "")
	git(t, r.Dir, "add", "-A")
	got := map[string]int{}
	for _, f := range staged(t, s) {
		got[f.Path] = f.Line
	}
	if got["x.dat"] != 1 || got["tricky.txt"] != 4 {
		t.Fatalf("%v", got)
	}
	if line, ok := got["topsecretname.md"]; !ok || line != 0 {
		t.Fatalf("file name not flagged: %v", got)
	}
}

func TestScansIndexNotWorktree(t *testing.T) {
	r, s := setup(t)
	add(t, s, "topsecretname", "n")
	write(t, r, "f", "topsecretname\n")
	git(t, r.Dir, "add", "f")
	write(t, r, "f", "clean\n")
	if len(staged(t, s)) != 1 {
		t.Fatal("staged content must be what is checked")
	}
}

func TestAllowLineAndFile(t *testing.T) {
	r, s := setup(t) // no store file exists yet: the salt is created on first use
	write(t, r, "f", "key AKIA"+"ABCDEFGHIJKLMNOP\n")
	git(t, r.Dir, "add", "f")
	f := staged(t, s)
	if len(f) != 1 {
		t.Fatalf("%+v", f)
	}
	if err := s.AllowFinding(f[0], false, ""); err != nil {
		t.Fatal(err)
	}
	if n := len(staged(t, s)); n != 0 {
		t.Fatalf("still %d after allow", n)
	}
	write(t, r, "f", "other AKIA"+"ABCDEFGHIJKLMNOP\n")
	git(t, r.Dir, "add", "f")
	if len(staged(t, s)) != 1 {
		t.Fatal("a line exception must not cover a different line")
	}
	b, _ := os.ReadFile(s.Path())
	if strings.Contains(string(b), "ABCDEFGH") {
		t.Fatal("exception stored the value")
	}
}

func TestMaskFixesIndexAndKeepsUnstagedWork(t *testing.T) {
	r, s := setup(t)
	add(t, s, "topsecretname", "codename")
	write(t, r, "f", "a topsecretname b\r\nkeep\r\n")
	git(t, r.Dir, "add", "f")
	write(t, r, "f", "a topsecretname b\r\nkeep\r\nunstaged\r\n")
	if _, err := s.Fix(staged(t, s)[0], Mask); err != nil {
		t.Fatal(err)
	}
	if got := git(t, r.Dir, "show", ":f"); got != "a [private:codename] b\r\nkeep\r\n" {
		t.Fatalf("index: %q", got)
	}
	b, _ := os.ReadFile(filepath.Join(r.Dir, "f"))
	if string(b) != "a [private:codename] b\r\nkeep\r\nunstaged\r\n" {
		t.Fatalf("worktree: %q", b)
	}
	if len(staged(t, s)) != 0 {
		t.Fatal("still flagged")
	}
}

func TestEnvValuesAreGuarded(t *testing.T) {
	r, s := setup(t)
	write(t, r, ".gitignore", ".env*\n")
	write(t, r, ".env", "APP_NAME=somethingpublic\nDB_PASSWORD=\"s3cr3t-value-9\"\n")
	write(t, r, "main.py", "x = 'somethingpublic'\np = 's3cr3t-value-9'\n")
	git(t, r.Dir, "add", "-A")
	f := staged(t, s)
	if len(f) != 1 || f[0].Label != "db-password" || f[0].Line != 2 {
		t.Fatalf("%+v", f)
	}
}

func TestRangeSeesMessagesAndRemovedSecrets(t *testing.T) {
	r, s := setup(t)
	write(t, r, "f", "base\n")
	git(t, r.Dir, "add", "f")
	git(t, r.Dir, "commit", "-qm", "base")
	base := strings.TrimSpace(git(t, r.Dir, "rev-parse", "HEAD"))
	add(t, s, "topsecretname", "n")
	write(t, r, "f", "topsecretname\n")
	git(t, r.Dir, "commit", "-qam", "add")
	write(t, r, "f", "gone\n")
	git(t, r.Dir, "commit", "-qam", "remove topsecretname")
	f, err := s.Range(base + "..HEAD")
	if err != nil || len(f) != 2 {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestHooksBlockARealCommit(t *testing.T) {
	r, s := setup(t)
	bin := filepath.Join(t.TempDir(), "styr")
	c := exec.Command("go", "build", "-o", bin, "../..")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	write(t, r, ".git/hooks/pre-commit", "#!/bin/sh\necho ran >> \"$(git rev-parse --show-toplevel)/.old\"\n")
	if err := os.Chmod(filepath.Join(r.Dir, ".git/hooks/pre-commit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Install(bin); err != nil {
		t.Fatal(err)
	}
	add(t, s, "topsecretname", "n")
	commit := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"commit"}, args...)...)
		cmd.Dir = r.Dir
		// No controlling terminal, so the hook cannot prompt.
		setsid(cmd)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	write(t, r, "f", "topsecretname\n")
	git(t, r.Dir, "add", "f")
	if out, err := commit("-m", "x"); err == nil || strings.Contains(out, "topsecretname") {
		t.Fatalf("content: err=%v %s", err, out)
	}
	write(t, r, "f", "fine\n")
	git(t, r.Dir, "add", "f")
	if out, err := commit("-m", "about topsecretname"); err == nil {
		t.Fatalf("message was not blocked: %s", out)
	}
	if out, err := commit("-m", "fine"); err != nil {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, ".old")); err != nil {
		t.Fatal("the existing hook was not kept")
	}
	remote := t.TempDir()
	git(t, remote, "init", "-q", "--bare")
	git(t, r.Dir, "remote", "add", "o", remote)
	git(t, r.Dir, "push", "-q", "o", "main")
	write(t, r, "f", "topsecretname\n")
	git(t, r.Dir, "commit", "-qam", "sneaky", "--no-verify")
	push := exec.Command("git", "push", "o", "main")
	push.Dir = r.Dir
	if out, err := push.CombinedOutput(); err == nil {
		t.Fatalf("push was not blocked: %s", out)
	}
	if err := s.Uninstall(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(r.Dir, ".git/hooks/pre-commit"))
	if !strings.Contains(string(b), "echo ran") {
		t.Fatal("original hook not restored")
	}
}

func TestRejectsBadTerms(t *testing.T) {
	_, s := setup(t)
	for _, x := range []Term{{Value: "ab"}, {Value: ".*", Regex: true}, {Value: "(", Regex: true}, {Value: "acme", Label: "acme-corp"}} {
		if _, err := s.Add(x, false); err == nil {
			t.Errorf("accepted %+v", x)
		}
	}
}

// A project that keeps its hooks in git must not get ours added to them.
func TestProjectHooksInGitStayClean(t *testing.T) {
	r, s := setup(t)
	bin := filepath.Join(t.TempDir(), "styr")
	if out, err := exec.Command("go", "build", "-o", bin, "../..").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	hook := func(name, body string) {
		write(t, r, "tools/my hooks/"+name, "#!/bin/sh\n"+body)
		if err := os.Chmod(filepath.Join(r.Dir, "tools/my hooks", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(t.TempDir(), "log")
	hook("pre-commit", "echo pre-commit >> '"+log+"'\n")
	hook("post-commit", "echo post-commit >> '"+log+"'\n")
	git(t, r.Dir, "add", ".")
	git(t, r.Dir, "commit", "-qm", "hooks")
	git(t, r.Dir, "config", "core.hooksPath", "tools/my hooks")
	clean := func(when string) {
		t.Helper()
		if out := git(t, r.Dir, "status", "--porcelain"); out != "" {
			t.Fatalf("%s: %s", when, out)
		}
	}
	// What 0.2.0 did to such a project.
	if err := os.Rename(filepath.Join(r.Dir, "tools/my hooks/pre-commit"), filepath.Join(r.Dir, "tools/my hooks/pre-commit.local")); err != nil {
		t.Fatal(err)
	}
	for _, n := range hookNames {
		hook(n, strings.TrimPrefix(hookScript(n, bin, `"$0.local"`), "#!/bin/sh\n"))
	}
	for _, when := range []string{"first install", "second install"} {
		if err := s.Install(bin); err != nil {
			t.Fatal(err)
		}
		clean(when)
		if st, err := s.Hooks(); err != nil || len(st.Missing) != 0 {
			t.Fatalf("%s: %+v %v", when, st, err)
		}
	}
	add(t, s, "topsecretname", "n")
	tree := filepath.Join(t.TempDir(), "linked")
	git(t, r.Dir, "worktree", "add", "-q", tree)
	for _, dir := range []string{r.Dir, tree} {
		_ = os.Remove(log)
		try := func(text string) error {
			if err := os.WriteFile(filepath.Join(dir, "f"), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
			git(t, dir, "add", "f")
			c := exec.Command("git", "commit", "-qm", "x")
			c.Dir = dir
			setsid(c)
			return c.Run()
		}
		if try("topsecretname\n") == nil {
			t.Fatal("the guard did not run in " + dir)
		}
		if err := try("fine\n"); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(log); string(b) != "pre-commit\npre-commit\npost-commit\n" {
			t.Fatalf("the project's own hooks: %q", b)
		}
	}
	if err := s.Uninstall(); err != nil {
		t.Fatal(err)
	}
	clean("uninstall")
	if got := strings.TrimSpace(git(t, r.Dir, "config", "core.hooksPath")); got != "tools/my hooks" {
		t.Fatal(got)
	}
}

// Tools like husky generate an ignored folder. There the hooks can live in it.
func TestIgnoredHooksFolderIsUsedAsBefore(t *testing.T) {
	r, s := setup(t)
	write(t, r, ".husky/_/.gitignore", "*\n")
	git(t, r.Dir, "config", "core.hooksPath", ".husky/_")
	if err := s.Install("styr"); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Hooks(); err != nil || len(st.Missing) != 0 || filepath.Base(st.Dir) != "_" {
		t.Fatalf("%+v %v", st, err)
	}
}

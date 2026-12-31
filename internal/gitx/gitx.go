// Package gitx is a thin wrapper around the git command line. styr shells out
// to git instead of linking an implementation, so it always agrees with what
// the user sees in their terminal.
package gitx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Repo is a git working tree.
type Repo struct {
	Dir string // absolute path of the working tree root
	// Env holds extra environment entries, such as GIT_INDEX_FILE, that hooks
	// need to pass through.
	Env []string
}

// ErrNotRepo means there is no repository there yet. Other failures, such as a
// repository owned by someone else, keep git's own message.
var ErrNotRepo = errors.New("not inside a git repository")

// Open resolves path to the root of the working tree that contains it.
func Open(path string) (*Repo, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s is %w", abs, ErrNotRepo)
	}
	r := &Repo{Dir: abs}
	top, err := r.Line("rev-parse", "--show-toplevel")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return nil, fmt.Errorf("%s is %w", abs, ErrNotRepo)
		}
		return nil, err
	}
	r.Dir = filepath.FromSlash(top)
	return r, nil
}

// Create makes a new repository in dir, and dir itself if needed.
func Create(dir string) (*Repo, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	if _, err := (&Repo{Dir: abs}).Line("init", "-q"); err != nil {
		return nil, err
	}
	return Open(abs)
}

// Error carries git's own message.
type Error struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = e.Err.Error()
	}
	args := e.Args
	for len(args) > 2 && args[0] == "-c" {
		args = args[2:]
	}
	return fmt.Sprintf("git %s: %s", args[0], msg)
}

func (r *Repo) run(stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotePath=false"}, args...)...)
	cmd.Dir = r.Dir
	cmd.Env = append(append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"), r.Env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if err := cmd.Run(); err != nil {
		return out.Bytes(), &Error{args, errb.String(), err}
	}
	return out.Bytes(), nil
}

// Bytes runs git and returns raw stdout.
func (r *Repo) Bytes(args ...string) ([]byte, error) { return r.run(nil, args...) }

// Input runs git with stdin.
func (r *Repo) Input(stdin []byte, args ...string) ([]byte, error) {
	if stdin == nil {
		stdin = []byte{}
	}
	return r.run(stdin, args...)
}

// Line runs git and returns trimmed stdout.
func (r *Repo) Line(args ...string) (string, error) {
	b, err := r.run(nil, args...)
	return strings.TrimSpace(string(b)), err
}

// Z runs git and splits NUL-separated output.
func (r *Repo) Z(args ...string) ([]string, error) {
	b, err := r.run(nil, args...)
	if err != nil {
		return nil, err
	}
	s := strings.TrimSuffix(string(b), "\x00")
	if s == "" {
		return nil, nil
	}
	return strings.Split(s, "\x00"), nil
}

// CommonDir is the .git directory shared by every worktree of the repository.
func (r *Repo) CommonDir() (string, error) {
	d, err := r.Line("rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(d) {
		d = filepath.Join(r.Dir, d)
	}
	return filepath.Clean(d), nil
}

// HasHead reports whether the repository has at least one commit.
func (r *Repo) HasHead() bool {
	_, err := r.Line("rev-parse", "--verify", "-q", "HEAD")
	return err == nil
}

// Branch returns the current branch, or a short hash when detached.
func (r *Repo) Branch() string {
	if b, err := r.Line("symbolic-ref", "--short", "-q", "HEAD"); err == nil && b != "" {
		return b
	}
	b, _ := r.Line("rev-parse", "--short", "HEAD")
	return b
}

// Files lists tracked files plus untracked files that are not ignored.
func (r *Repo) Files() ([]string, error) {
	return r.Z("ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate")
}

// SafePath joins a repository-relative path and refuses anything that leaves
// the working tree, enters .git, or passes through a symlink that does.
func (r *Repo) SafePath(rel string) (string, error) {
	rel = filepath.FromSlash(rel)
	if rel == "" || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("path is outside the project: %q", rel)
	}
	for _, part := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") {
			return "", fmt.Errorf("path is inside .git: %q", rel)
		}
	}
	full := filepath.Join(r.Dir, rel)
	root, err := filepath.EvalSymlinks(r.Dir)
	if err != nil {
		return "", err
	}
	// Resolve the deepest part that exists.
	probe := full
	for {
		real, err := filepath.EvalSymlinks(probe)
		if err == nil {
			back, err := filepath.Rel(root, real)
			if err != nil || (back != "." && !filepath.IsLocal(back)) {
				return "", fmt.Errorf("path leaves the project through a link: %q", rel)
			}
			if back == ".git" || strings.HasPrefix(back, ".git"+string(filepath.Separator)) {
				return "", fmt.Errorf("path is inside .git: %q", rel)
			}
			return full, nil
		}
		if _, lerr := os.Lstat(probe); lerr == nil {
			return "", fmt.Errorf("path is a broken link: %q", rel)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return full, nil
		}
		probe = parent
	}
}

// WriteFile replaces a file atomically so readers never see half a file.
func WriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Write through links: replacing CLAUDE.md -> AGENTS.md with a plain
	// file would silently split the two.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if st, err := os.Stat(path); err == nil {
		perm = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".styr-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(perm)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
